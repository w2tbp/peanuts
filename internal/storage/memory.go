package storage

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

var _ memory.Store = (*DB)(nil)

const chunkCols = `c.id, c.channel_id, c.scope, c.peer_id, c.session_id, c.seq_start, c.seq_end, c.kind, c.text, c.importance, c.dims, COALESCE(c.embed_model, ''), c.status, c.created_at, c.updated_at`

const chunkColsWithVector = `c.id, c.channel_id, c.scope, c.peer_id, c.session_id, c.seq_start, c.seq_end, c.kind, c.text, c.importance, c.vector, c.dims, COALESCE(c.embed_model, ''), c.status, c.created_at, c.updated_at`

func encodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	buf := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func scanMemoryChunk(sc rowScanner, withVector bool) (memory.Chunk, error) {
	var (
		c       memory.Chunk
		scope   string
		dims    sql.NullInt64
		blob    []byte
		created int64
		updated int64
		scanErr error
	)
	if withVector {
		scanErr = sc.Scan(&c.ID, &c.ChannelID, &scope, &c.PeerID, &c.SessionID, &c.SeqStart, &c.SeqEnd, &c.Kind, &c.Text, &c.Importance, &blob, &dims, &c.EmbedModel, &c.Status, &created, &updated)
	} else {
		scanErr = sc.Scan(&c.ID, &c.ChannelID, &scope, &c.PeerID, &c.SessionID, &c.SeqStart, &c.SeqEnd, &c.Kind, &c.Text, &c.Importance, &dims, &c.EmbedModel, &c.Status, &created, &updated)
	}
	if scanErr != nil {
		return memory.Chunk{}, scanErr
	}
	c.Scope = channel.Scope(scope)
	if dims.Valid {
		c.Dims = int(dims.Int64)
	}
	if withVector {
		c.Vector = decodeVector(blob)
	}
	c.CreatedAt = unixTime(created)
	c.UpdatedAt = unixTime(updated)
	return c, nil
}

func (db *DB) InsertChunk(ctx context.Context, c memory.Chunk) (int64, error) {
	kind := c.Kind
	if kind == "" {
		kind = memory.KindTranscript
	}
	status := c.Status
	if status == "" {
		status = memory.StatusActive
	}
	now := time.Now()
	created := c.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := c.UpdatedAt
	if updated.IsZero() {
		updated = created
	}
	var (
		vectorArg any
		dimsArg   any
	)
	if len(c.Vector) > 0 {
		vectorArg = encodeVector(c.Vector)
		dimsArg = len(c.Vector)
	}
	res, err := db.sql.ExecContext(ctx,
		`INSERT INTO mem_chunks (channel_id, scope, peer_id, session_id, seq_start, seq_end, kind, text, importance, vector, dims, embed_model, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ChannelID, string(c.Scope), c.PeerID, c.SessionID, c.SeqStart, c.SeqEnd, kind, c.Text, c.Importance,
		vectorArg, dimsArg, c.EmbedModel, status, created.Unix(), updated.Unix())
	if err != nil {
		return 0, fmt.Errorf("storage: insert chunk: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("storage: insert chunk id: %w", err)
	}
	return id, nil
}

func (db *DB) ChunkCursor(ctx context.Context, sessionID string) (int64, error) {
	if sessionID == "" {
		return 0, nil
	}
	var cursor int64
	if err := db.sql.QueryRowContext(ctx,
		`SELECT MAX(
		   COALESCE((SELECT MAX(seq_end) FROM mem_chunks WHERE session_id = ?), 0),
		   COALESCE((SELECT cursor FROM mem_chunk_cursors WHERE session_id = ?), 0)
		 )`, sessionID, sessionID).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("storage: chunk cursor: %w", err)
	}
	return cursor, nil
}

// preserveChunkCursorTx records each session's highest chunked seq before
// chunks are deleted so background backfill never recreates forgotten rows.
func preserveChunkCursorTx(ctx context.Context, tx *sql.Tx, where string, args []any) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT session_id, MAX(seq_end) FROM mem_chunks WHERE `+where+` AND session_id <> '' GROUP BY session_id`,
		args...)
	if err != nil {
		return err
	}
	type mark struct {
		sessionID string
		seq       int64
	}
	var marks []mark
	for rows.Next() {
		var m mark
		if err := rows.Scan(&m.sessionID, &m.seq); err != nil {
			rows.Close()
			return err
		}
		marks = append(marks, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, m := range marks {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mem_chunk_cursors (session_id, cursor) VALUES (?, ?)
			 ON CONFLICT(session_id) DO UPDATE SET cursor = CASE WHEN excluded.cursor > cursor THEN excluded.cursor ELSE cursor END`,
			m.sessionID, m.seq); err != nil {
			return err
		}
	}
	return nil
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func likePattern(term string) string {
	return "%" + escapeLike(strings.ToLower(term)) + "%"
}

func (db *DB) SearchChunks(ctx context.Context, req memory.SearchRequest) ([]memory.ScoredChunk, error) {
	if req.ChannelID == "" || req.Scope == "" || req.PeerID == "" || len(req.Terms) == 0 || req.Limit <= 0 {
		return nil, nil
	}
	limit := req.Limit
	if limit > 200 {
		limit = 200
	}
	var long, short []string
	seen := make(map[string]bool, len(req.Terms))
	for _, term := range req.Terms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		if memory.IsTrigramTerm(t) {
			long = append(long, t)
		} else {
			short = append(short, t)
		}
	}
	if len(long)+len(short) == 0 {
		return nil, nil
	}

	useFTS := db.fts && len(long) > 0
	from := ` FROM mem_chunks c`
	where := []string{
		`c.channel_id = ?`, `c.scope = ?`, `c.peer_id = ?`,
		`c.status = 'active'`,
		`c.channel_id <> ''`, `c.scope <> ''`, `c.peer_id <> ''`,
	}
	args := []any{req.ChannelID, string(req.Scope), req.PeerID}
	order := `c.id DESC`
	if useFTS {
		from += ` JOIN mem_chunks_fts ON mem_chunks_fts.rowid = c.id`
		phrases := make([]string, len(long))
		for i, t := range long {
			phrases[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
		}
		where = append(where, `mem_chunks_fts MATCH ?`)
		args = append(args, strings.Join(phrases, " AND "))
		order = `bm25(mem_chunks_fts) ASC, c.id DESC`
		for _, t := range short {
			where = append(where, `c.text LIKE ? ESCAPE '\'`)
			args = append(args, likePattern(t))
		}
	} else {
		for _, t := range append(append([]string{}, long...), short...) {
			where = append(where, `c.text LIKE ? ESCAPE '\'`)
			args = append(args, likePattern(t))
		}
	}

	query := `SELECT ` + chunkCols + from + ` WHERE ` + strings.Join(where, " AND ") + ` ORDER BY ` + order + ` LIMIT ?`
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("storage: search chunks: %w", err)
	}
	defer rows.Close()
	var out []memory.ScoredChunk
	for rows.Next() {
		c, err := scanMemoryChunk(rows, false)
		if err != nil {
			return nil, fmt.Errorf("storage: scan chunk: %w", err)
		}
		out = append(out, memory.ScoredChunk{Chunk: c})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: search chunks rows: %w", err)
	}
	return out, nil
}

func (db *DB) ScanActiveChunks(ctx context.Context, filter memory.ScanFilter, fn func(memory.Chunk) error) error {
	if filter.ChannelID == "" || filter.Scope == "" || filter.PeerID == "" || fn == nil {
		return nil
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+chunkColsWithVector+`
		 FROM mem_chunks c
		 WHERE c.channel_id = ? AND c.scope = ? AND c.peer_id = ? AND c.status = 'active'
		   AND c.channel_id <> '' AND c.scope <> '' AND c.peer_id <> ''
		 ORDER BY c.id ASC`,
		filter.ChannelID, string(filter.Scope), filter.PeerID)
	if err != nil {
		return fmt.Errorf("storage: scan active chunks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		c, err := scanMemoryChunk(rows, true)
		if err != nil {
			return fmt.Errorf("storage: scan active chunk: %w", err)
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("storage: scan active chunks rows: %w", err)
	}
	return nil
}

func (db *DB) PendingVectors(ctx context.Context, model string, dims, limit int) ([]memory.Chunk, error) {
	if limit <= 0 {
		limit = 32
	}
	if limit > 256 {
		limit = 256
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+chunkCols+`
		 FROM mem_chunks c
		 WHERE c.status = 'active' AND c.text <> ''
		   AND (c.vector IS NULL OR c.dims IS NULL OR c.dims <> ? OR COALESCE(c.embed_model, '') <> ?)
		 ORDER BY c.id ASC LIMIT ?`,
		dims, model, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: pending vectors: %w", err)
	}
	defer rows.Close()
	var out []memory.Chunk
	for rows.Next() {
		c, err := scanMemoryChunk(rows, false)
		if err != nil {
			return nil, fmt.Errorf("storage: scan pending vector: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: pending vectors rows: %w", err)
	}
	return out, nil
}

func (db *DB) UpdateChunkVector(ctx context.Context, id int64, vector []float32, model string, dims int) error {
	var (
		vectorArg any
		dimsArg   any
	)
	if len(vector) > 0 {
		vectorArg = encodeVector(vector)
		dimsArg = len(vector)
	}
	_, err := db.sql.ExecContext(ctx,
		`UPDATE mem_chunks SET vector = ?, dims = ?, embed_model = ?, updated_at = ? WHERE id = ?`,
		vectorArg, dimsArg, model, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("storage: update chunk vector: %w", err)
	}
	return nil
}

// AdminSearchFilter narrows an admin memory search. Empty fields match all.
type AdminSearchFilter struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
}

// AdminSearchChunks searches active chunks across peers using AND-ed LIKE
// terms. It is an admin-only read path and is not used by runtime recall.
func (db *DB) AdminSearchChunks(ctx context.Context, terms []string, filter AdminSearchFilter, limit int) ([]memory.Chunk, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	seen := make(map[string]bool, len(terms))
	var clean []string
	for _, t := range terms {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		clean = append(clean, t)
	}
	if len(clean) == 0 {
		return nil, nil
	}
	where := []string{`c.status = 'active'`}
	args := make([]any, 0, len(clean)+4)
	if filter.ChannelID != "" {
		where = append(where, `c.channel_id = ?`)
		args = append(args, filter.ChannelID)
	}
	if filter.Scope != "" {
		where = append(where, `c.scope = ?`)
		args = append(args, string(filter.Scope))
	}
	if filter.PeerID != "" {
		where = append(where, `c.peer_id = ?`)
		args = append(args, filter.PeerID)
	}
	for _, t := range clean {
		where = append(where, `c.text LIKE ? ESCAPE '\'`)
		args = append(args, likePattern(t))
	}
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+chunkCols+` FROM mem_chunks c WHERE `+strings.Join(where, " AND ")+` ORDER BY c.id DESC LIMIT ?`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("storage: admin search chunks: %w", err)
	}
	defer rows.Close()
	var out []memory.Chunk
	for rows.Next() {
		c, err := scanMemoryChunk(rows, false)
		if err != nil {
			return nil, fmt.Errorf("storage: scan admin chunk: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: admin search chunks rows: %w", err)
	}
	return out, nil
}

// PeerMemoryStats aggregates chunk counts for one peer.
type PeerMemoryStats struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Chunks    int64
	Active    int64
	Embedded  int64
	LastAt    time.Time
}

// MemoryStats is the aggregate overview returned by the admin memory page.
type MemoryStats struct {
	Total           int64
	Active          int64
	Archived        int64
	Unattributed    int64
	Embedded        int64
	PendingVectors  int64
	Facts           int64
	FactsActive     int64
	Diaries         int64
	DiariesActive   int64
	Edges           int64
	EdgesActive     int64
	LatestCreatedAt time.Time
	Peers           []PeerMemoryStats
}

// MemoryStats aggregates mem_chunks counts. When model/dims describe a
// configured embedder, pending vectors also count chunks whose model or
// dimension does not match it.
func (db *DB) MemoryStats(ctx context.Context, model string, dims int) (MemoryStats, error) {
	var out MemoryStats
	var latest int64
	err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*),
		        COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'archived' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'unattributed' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'active' AND vector IS NOT NULL AND dims IS NOT NULL THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'active' AND text <> '' AND ? > 0 AND (vector IS NULL OR dims IS NULL OR dims <> ? OR COALESCE(embed_model, '') <> ?) THEN 1 ELSE 0 END), 0),
		        COALESCE(MAX(created_at), 0)
		 FROM mem_chunks`, dims, dims, model).
		Scan(&out.Total, &out.Active, &out.Archived, &out.Unattributed, &out.Embedded, &out.PendingVectors, &latest)
	if err != nil {
		return MemoryStats{}, fmt.Errorf("storage: memory stats: %w", err)
	}
	if latest > 0 {
		out.LatestCreatedAt = unixTime(latest)
	}
	if err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0) FROM mem_facts`).
		Scan(&out.Facts, &out.FactsActive); err != nil {
		return MemoryStats{}, fmt.Errorf("storage: fact stats: %w", err)
	}
	if err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0) FROM mem_diary`).
		Scan(&out.Diaries, &out.DiariesActive); err != nil {
		return MemoryStats{}, fmt.Errorf("storage: diary stats: %w", err)
	}
	if err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0) FROM mem_edges`).
		Scan(&out.Edges, &out.EdgesActive); err != nil {
		return MemoryStats{}, fmt.Errorf("storage: edge stats: %w", err)
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT channel_id, scope, peer_id, COUNT(*),
		        SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END),
		        SUM(CASE WHEN status = 'active' AND vector IS NOT NULL AND dims IS NOT NULL THEN 1 ELSE 0 END),
		        MAX(created_at)
		 FROM mem_chunks
		 WHERE channel_id <> '' AND scope <> '' AND peer_id <> ''
		 GROUP BY channel_id, scope, peer_id
		 ORDER BY COUNT(*) DESC, peer_id ASC
		 LIMIT 100`)
	if err != nil {
		return MemoryStats{}, fmt.Errorf("storage: memory peer stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			p      PeerMemoryStats
			scope  string
			lastAt int64
		)
		if err := rows.Scan(&p.ChannelID, &scope, &p.PeerID, &p.Chunks, &p.Active, &p.Embedded, &lastAt); err != nil {
			return MemoryStats{}, fmt.Errorf("storage: scan memory peer stats: %w", err)
		}
		p.Scope = channel.Scope(scope)
		if lastAt > 0 {
			p.LastAt = unixTime(lastAt)
		}
		out.Peers = append(out.Peers, p)
	}
	if err := rows.Err(); err != nil {
		return MemoryStats{}, fmt.Errorf("storage: memory peer stats rows: %w", err)
	}
	return out, nil
}

func peerChunkWhere(channelID string, scope channel.Scope, peerID string) (string, []any) {
	where := []string{`peer_id = ?`}
	args := []any{peerID}
	if channelID != "" {
		where = append(where, `channel_id = ?`)
		args = append(args, channelID)
	}
	if scope != "" {
		where = append(where, `scope = ?`)
		args = append(args, string(scope))
	}
	return strings.Join(where, " AND "), args
}

// ArchiveChunksByPeer marks a peer's chunks archived (hidden from recall but
// retained in storage).
func (db *DB) ArchiveChunksByPeer(ctx context.Context, channelID string, scope channel.Scope, peerID string) (int64, error) {
	if strings.TrimSpace(peerID) == "" {
		return 0, fmt.Errorf("storage: archive chunks: empty peer id")
	}
	where, args := peerChunkWhere(channelID, scope, peerID)
	args = append([]any{time.Now().Unix()}, args...)
	res, err := db.sql.ExecContext(ctx,
		`UPDATE mem_chunks SET status = 'archived', updated_at = ? WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("storage: archive chunks by peer: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteChunksByPeer permanently deletes all chunks belonging to a peer.
func (db *DB) DeleteChunksByPeer(ctx context.Context, channelID string, scope channel.Scope, peerID string) (int64, error) {
	if strings.TrimSpace(peerID) == "" {
		return 0, fmt.Errorf("storage: delete chunks: empty peer id")
	}
	where, args := peerChunkWhere(channelID, scope, peerID)
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("storage: delete chunks begin: %w", err)
	}
	defer tx.Rollback()
	if err := preserveChunkCursorTx(ctx, tx, where, args); err != nil {
		return 0, fmt.Errorf("storage: delete chunks preserve cursor: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM mem_chunks WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("storage: delete chunks by peer: %w", err)
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("storage: delete chunks commit: %w", err)
	}
	return n, nil
}
