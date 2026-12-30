package storage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

var (
	_ memory.FactStore   = (*DB)(nil)
	_ memory.ForgetStore = (*DB)(nil)
)

const factCols = `id, channel_id, scope, peer_id, shared, subject, predicate, object, statement, confidence, importance, COALESCE(source_chunk_id, 0), status, created_at, updated_at`

func scanFact(sc rowScanner) (memory.Fact, error) {
	var (
		f       memory.Fact
		scope   string
		shared  int
		created int64
		updated int64
	)
	if err := sc.Scan(&f.ID, &f.ChannelID, &scope, &f.PeerID, &shared, &f.Subject, &f.Predicate, &f.Object,
		&f.Statement, &f.Confidence, &f.Importance, &f.SourceChunkID, &f.Status, &created, &updated); err != nil {
		return memory.Fact{}, err
	}
	f.Scope = channel.Scope(scope)
	f.Shared = shared != 0
	f.CreatedAt = unixTime(created)
	f.UpdatedAt = unixTime(updated)
	return f, nil
}

func (db *DB) InsertFact(ctx context.Context, f memory.Fact) (int64, error) {
	if strings.TrimSpace(f.ChannelID) == "" || strings.TrimSpace(string(f.Scope)) == "" || strings.TrimSpace(f.PeerID) == "" {
		return 0, fmt.Errorf("storage: insert fact: attribution required")
	}
	if strings.TrimSpace(f.Statement) == "" {
		return 0, fmt.Errorf("storage: insert fact: empty statement")
	}
	status := f.Status
	if status == "" {
		status = memory.StatusActive
	}
	now := time.Now()
	created := f.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := f.UpdatedAt
	if updated.IsZero() {
		updated = created
	}
	shared := 0
	if f.Shared {
		shared = 1
	}
	var source any
	if f.SourceChunkID > 0 {
		source = f.SourceChunkID
	}
	res, err := db.sql.ExecContext(ctx,
		`INSERT INTO mem_facts (channel_id, scope, peer_id, shared, subject, predicate, object, statement, confidence, importance, source_chunk_id, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ChannelID, string(f.Scope), f.PeerID, shared, f.Subject, f.Predicate, f.Object, f.Statement,
		f.Confidence, f.Importance, source, status, created.Unix(), updated.Unix())
	if err != nil {
		return 0, fmt.Errorf("storage: insert fact: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("storage: insert fact id: %w", err)
	}
	return id, nil
}

func (db *DB) SearchFacts(ctx context.Context, q memory.FactQuery) ([]memory.Fact, error) {
	if q.ChannelID == "" || q.Scope == "" || q.PeerID == "" || len(q.Terms) == 0 || q.Limit <= 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit > 200 {
		limit = 200
	}
	where := []string{
		`channel_id = ?`, `scope = ?`, `peer_id = ?`,
		`status = 'active'`,
		`channel_id <> ''`, `scope <> ''`, `peer_id <> ''`,
	}
	args := []any{q.ChannelID, string(q.Scope), q.PeerID}
	seen := make(map[string]bool, len(q.Terms))
	for _, term := range q.Terms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		p := likePattern(t)
		where = append(where, `(LOWER(statement) LIKE ? ESCAPE '\' OR LOWER(subject) LIKE ? ESCAPE '\' OR LOWER(predicate) LIKE ? ESCAPE '\' OR LOWER(object) LIKE ? ESCAPE '\')`)
		args = append(args, p, p, p, p)
	}
	if len(seen) == 0 {
		return nil, nil
	}
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+factCols+` FROM mem_facts WHERE `+strings.Join(where, " AND ")+` ORDER BY importance DESC, updated_at DESC, id DESC LIMIT ?`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("storage: search facts: %w", err)
	}
	defer rows.Close()
	var out []memory.Fact
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan fact: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: search facts rows: %w", err)
	}
	return out, nil
}

// ForgetPeer applies break/archive/delete to all memory records of one peer
// inside a single transaction.
func (db *DB) ForgetPeer(ctx context.Context, channelID string, scope channel.Scope, peerID string, mode memory.ForgetMode) (memory.ForgetResult, error) {
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return memory.ForgetResult{}, fmt.Errorf("storage: forget peer: empty peer id")
	}
	if mode == "" {
		mode = memory.ForgetBreak
	}
	switch mode {
	case memory.ForgetBreak, memory.ForgetArchive, memory.ForgetDelete:
	default:
		return memory.ForgetResult{}, fmt.Errorf("storage: forget peer: invalid mode %q", mode)
	}
	where, args := peerChunkWhere(channelID, scope, peerID)
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return memory.ForgetResult{}, fmt.Errorf("storage: forget peer begin: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	run := func(stmt string, stmtArgs ...any) (int64, error) {
		res, err := tx.ExecContext(ctx, stmt, stmtArgs...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	updateArgs := func() []any { return append([]any{now}, args...) }
	var out memory.ForgetResult
	switch mode {
	case memory.ForgetBreak:
		if out.Chunks, err = run(`UPDATE mem_chunks SET status = 'forgotten', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
			if out.Facts, err = run(`UPDATE mem_facts SET status = 'forgotten', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
				if out.Diaries, err = run(`UPDATE mem_diary SET status = 'forgotten', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
					out.Edges, err = run(`DELETE FROM mem_edges WHERE `+where, args...)
				}
			}
		}
	case memory.ForgetArchive:
		if out.Chunks, err = run(`UPDATE mem_chunks SET status = 'archived', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
			if out.Facts, err = run(`UPDATE mem_facts SET status = 'archived', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
				if out.Diaries, err = run(`UPDATE mem_diary SET status = 'archived', updated_at = ? WHERE `+where, updateArgs()...); err == nil {
					out.Edges, err = run(`UPDATE mem_edges SET status = 'archived', updated_at = ? WHERE `+where, updateArgs()...)
				}
			}
		}
	case memory.ForgetDelete:
		if err = preserveChunkCursorTx(ctx, tx, where, args); err == nil {
			if out.Chunks, err = run(`DELETE FROM mem_chunks WHERE `+where, args...); err == nil {
				if out.Facts, err = run(`DELETE FROM mem_facts WHERE `+where, args...); err == nil {
					if out.Diaries, err = run(`DELETE FROM mem_diary WHERE `+where, args...); err == nil {
						out.Edges, err = run(`DELETE FROM mem_edges WHERE `+where, args...)
					}
				}
			}
		}
	}
	if err != nil {
		return memory.ForgetResult{}, fmt.Errorf("storage: forget peer: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return memory.ForgetResult{}, fmt.Errorf("storage: forget peer commit: %w", err)
	}
	return out, nil
}
