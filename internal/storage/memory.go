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
		`SELECT COALESCE(MAX(seq_end), 0) FROM mem_chunks WHERE session_id = ?`, sessionID).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("storage: chunk cursor: %w", err)
	}
	return cursor, nil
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
