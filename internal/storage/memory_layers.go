package storage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

var _ memory.LayerStore = (*DB)(nil)

const diaryCols = `id, channel_id, scope, peer_id, day, content, mood, decay, status, created_at, updated_at`

const edgeCols = `id, channel_id, scope, peer_id, src, rel, dst, weight, COALESCE(source_fact_id, 0), status, created_at, updated_at`

func scanDiary(sc rowScanner) (memory.Diary, error) {
	var (
		d       memory.Diary
		scope   string
		created int64
		updated int64
	)
	if err := sc.Scan(&d.ID, &d.ChannelID, &scope, &d.PeerID, &d.Day, &d.Content, &d.Mood, &d.Decay, &d.Status, &created, &updated); err != nil {
		return memory.Diary{}, err
	}
	d.Scope = channel.Scope(scope)
	d.CreatedAt = unixTime(created)
	d.UpdatedAt = unixTime(updated)
	return d, nil
}

func scanEdge(sc rowScanner) (memory.Edge, error) {
	var (
		e       memory.Edge
		scope   string
		created int64
		updated int64
	)
	if err := sc.Scan(&e.ID, &e.ChannelID, &scope, &e.PeerID, &e.Src, &e.Rel, &e.Dst, &e.Weight, &e.SourceFactID, &e.Status, &created, &updated); err != nil {
		return memory.Edge{}, err
	}
	e.Scope = channel.Scope(scope)
	e.CreatedAt = unixTime(created)
	e.UpdatedAt = unixTime(updated)
	return e, nil
}

func cleanTerms(terms []string) []string {
	seen := make(map[string]bool, len(terms))
	var out []string
	for _, term := range terms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func (db *DB) UpsertDiary(ctx context.Context, d memory.Diary) (int64, error) {
	if strings.TrimSpace(d.ChannelID) == "" || strings.TrimSpace(string(d.Scope)) == "" || strings.TrimSpace(d.PeerID) == "" {
		return 0, fmt.Errorf("storage: upsert diary: attribution required")
	}
	if strings.TrimSpace(d.Day) == "" || strings.TrimSpace(d.Content) == "" {
		return 0, fmt.Errorf("storage: upsert diary: day and content required")
	}
	status := d.Status
	if status == "" {
		status = memory.StatusActive
	}
	decay := d.Decay
	if decay <= 0 {
		decay = 1
	}
	now := time.Now()
	created := d.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := d.UpdatedAt
	if updated.IsZero() {
		updated = now
	}
	var id int64
	err := db.sql.QueryRowContext(ctx,
		`INSERT INTO mem_diary (channel_id, scope, peer_id, day, content, mood, decay, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, scope, peer_id, day) DO UPDATE SET
		   content = excluded.content,
		   mood = excluded.mood,
		   decay = excluded.decay,
		   status = excluded.status,
		   updated_at = excluded.updated_at
		 RETURNING id`,
		d.ChannelID, string(d.Scope), d.PeerID, d.Day, d.Content, d.Mood, decay, status, created.Unix(), updated.Unix()).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("storage: upsert diary: %w", err)
	}
	return id, nil
}

func (db *DB) SearchDiaries(ctx context.Context, q memory.DiaryQuery) ([]memory.Diary, error) {
	if q.ChannelID == "" || q.Scope == "" || q.PeerID == "" || q.Limit <= 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit > 200 {
		limit = 200
	}
	terms := cleanTerms(q.Terms)
	if len(terms) == 0 {
		return nil, nil
	}
	where := []string{
		`channel_id = ?`, `scope = ?`, `peer_id = ?`, `status = 'active'`,
		`channel_id <> ''`, `scope <> ''`, `peer_id <> ''`,
	}
	args := []any{q.ChannelID, string(q.Scope), q.PeerID}
	for _, t := range terms {
		where = append(where, `LOWER(content) LIKE ? ESCAPE '\'`)
		args = append(args, likePattern(t))
	}
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+diaryCols+` FROM mem_diary WHERE `+strings.Join(where, " AND ")+` ORDER BY day DESC, decay DESC, id DESC LIMIT ?`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("storage: search diaries: %w", err)
	}
	defer rows.Close()
	var out []memory.Diary
	for rows.Next() {
		d, err := scanDiary(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan diary: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: search diaries rows: %w", err)
	}
	return out, nil
}

func (db *DB) ReplaceEdges(ctx context.Context, peer memory.PeerRef, edges []memory.Edge) (int, error) {
	if strings.TrimSpace(peer.ChannelID) == "" || strings.TrimSpace(string(peer.Scope)) == "" || strings.TrimSpace(peer.PeerID) == "" {
		return 0, fmt.Errorf("storage: replace edges: attribution required")
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("storage: replace edges begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM mem_edges WHERE channel_id = ? AND scope = ? AND peer_id = ? AND status = 'active'`,
		peer.ChannelID, string(peer.Scope), peer.PeerID); err != nil {
		return 0, fmt.Errorf("storage: replace edges clear: %w", err)
	}
	now := time.Now()
	inserted := 0
	for _, e := range edges {
		src, rel, dst := strings.TrimSpace(e.Src), strings.TrimSpace(e.Rel), strings.TrimSpace(e.Dst)
		if src == "" || rel == "" || dst == "" {
			continue
		}
		weight := e.Weight
		if weight <= 0 {
			weight = 1
		}
		var sourceFact any
		if e.SourceFactID > 0 {
			sourceFact = e.SourceFactID
		}
		created := e.CreatedAt
		if created.IsZero() {
			created = now
		}
		updated := e.UpdatedAt
		if updated.IsZero() {
			updated = now
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mem_edges (channel_id, scope, peer_id, src, rel, dst, weight, source_fact_id, status, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			peer.ChannelID, string(peer.Scope), peer.PeerID, src, rel, dst, weight, sourceFact, memory.StatusActive, created.Unix(), updated.Unix()); err != nil {
			return 0, fmt.Errorf("storage: replace edges insert: %w", err)
		}
		inserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("storage: replace edges commit: %w", err)
	}
	return inserted, nil
}

func (db *DB) SearchEdges(ctx context.Context, q memory.EdgeQuery) ([]memory.Edge, error) {
	if q.ChannelID == "" || q.Scope == "" || q.PeerID == "" || q.Limit <= 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit > 200 {
		limit = 200
	}
	terms := cleanTerms(q.Terms)
	if len(terms) == 0 {
		return nil, nil
	}
	where := []string{
		`channel_id = ?`, `scope = ?`, `peer_id = ?`, `status = 'active'`,
		`channel_id <> ''`, `scope <> ''`, `peer_id <> ''`,
	}
	args := []any{q.ChannelID, string(q.Scope), q.PeerID}
	for _, t := range terms {
		p := likePattern(t)
		where = append(where, `(LOWER(src) LIKE ? ESCAPE '\' OR LOWER(rel) LIKE ? ESCAPE '\' OR LOWER(dst) LIKE ? ESCAPE '\')`)
		args = append(args, p, p, p)
	}
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+edgeCols+` FROM mem_edges WHERE `+strings.Join(where, " AND ")+` ORDER BY weight DESC, updated_at DESC, id DESC LIMIT ?`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("storage: search edges: %w", err)
	}
	defer rows.Close()
	var out []memory.Edge
	for rows.Next() {
		e, err := scanEdge(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan edge: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: search edges rows: %w", err)
	}
	return out, nil
}

func (db *DB) ConsolidatePeers(ctx context.Context, from, to time.Time, limit int) ([]memory.PeerRef, error) {
	if from.IsZero() || !to.After(from) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 500
	}
	if limit > 2000 {
		limit = 2000
	}
	fromS, toS := from.Unix(), to.Unix()
	rows, err := db.sql.QueryContext(ctx,
		`SELECT channel_id, scope, peer_id FROM (
		   SELECT channel_id, scope, peer_id FROM mem_chunks
		   WHERE status = 'active' AND created_at >= ? AND created_at < ?
		     AND channel_id <> '' AND scope <> '' AND peer_id <> ''
		   UNION
		   SELECT channel_id, scope, peer_id FROM mem_facts
		   WHERE status = 'active'
		     AND ((created_at >= ? AND created_at < ?) OR (updated_at >= ? AND updated_at < ?))
		     AND channel_id <> '' AND scope <> '' AND peer_id <> ''
		 ) ORDER BY channel_id, scope, peer_id LIMIT ?`,
		fromS, toS, fromS, toS, fromS, toS, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: consolidate peers: %w", err)
	}
	defer rows.Close()
	var out []memory.PeerRef
	for rows.Next() {
		var p memory.PeerRef
		var scope string
		if err := rows.Scan(&p.ChannelID, &scope, &p.PeerID); err != nil {
			return nil, fmt.Errorf("storage: scan consolidate peer: %w", err)
		}
		p.Scope = channel.Scope(scope)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: consolidate peers rows: %w", err)
	}
	return out, nil
}

func (db *DB) ChunksBetween(ctx context.Context, peer memory.PeerRef, from, to time.Time, limit int) ([]memory.Chunk, error) {
	if !validPeerRef(peer) || from.IsZero() || !to.After(from) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+chunkCols+`
		 FROM mem_chunks c
		 WHERE c.channel_id = ? AND c.scope = ? AND c.peer_id = ? AND c.status = 'active'
		   AND c.created_at >= ? AND c.created_at < ?
		 ORDER BY c.importance DESC, c.id DESC LIMIT ?`,
		peer.ChannelID, string(peer.Scope), peer.PeerID, from.Unix(), to.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("storage: chunks between: %w", err)
	}
	defer rows.Close()
	var out []memory.Chunk
	for rows.Next() {
		c, err := scanMemoryChunk(rows, false)
		if err != nil {
			return nil, fmt.Errorf("storage: scan chunk between: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: chunks between rows: %w", err)
	}
	return out, nil
}

func (db *DB) FactsTouchedBetween(ctx context.Context, peer memory.PeerRef, from, to time.Time, limit int) ([]memory.Fact, error) {
	if !validPeerRef(peer) || from.IsZero() || !to.After(from) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	fromS, toS := from.Unix(), to.Unix()
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+factCols+`
		 FROM mem_facts
		 WHERE channel_id = ? AND scope = ? AND peer_id = ? AND status = 'active'
		   AND ((created_at >= ? AND created_at < ?) OR (updated_at >= ? AND updated_at < ?))
		 ORDER BY importance DESC, updated_at DESC, id DESC LIMIT ?`,
		peer.ChannelID, string(peer.Scope), peer.PeerID, fromS, toS, fromS, toS, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: facts touched between: %w", err)
	}
	defer rows.Close()
	var out []memory.Fact
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan fact touched: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: facts touched rows: %w", err)
	}
	return out, nil
}

func (db *DB) ActiveFacts(ctx context.Context, peer memory.PeerRef, limit int) ([]memory.Fact, error) {
	if !validPeerRef(peer) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+factCols+`
		 FROM mem_facts
		 WHERE channel_id = ? AND scope = ? AND peer_id = ? AND status = 'active'
		 ORDER BY importance DESC, updated_at DESC, id DESC LIMIT ?`,
		peer.ChannelID, string(peer.Scope), peer.PeerID, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: active facts: %w", err)
	}
	defer rows.Close()
	var out []memory.Fact
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan active fact: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: active facts rows: %w", err)
	}
	return out, nil
}

func validPeerRef(p memory.PeerRef) bool {
	return strings.TrimSpace(p.ChannelID) != "" && strings.TrimSpace(string(p.Scope)) != "" && strings.TrimSpace(p.PeerID) != ""
}
