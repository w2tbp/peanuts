package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

var _ session.Store = (*DB)(nil)

const sessionCols = `id, channel_id, scope, peer_id, title, model, preset, epoch, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSession(sc rowScanner) (session.Session, error) {
	var s session.Session
	var scope string
	var created, updated int64
	if err := sc.Scan(&s.ID, &s.ChannelID, &scope, &s.PeerID, &s.Title, &s.Model, &s.Preset, &s.Epoch, &created, &updated); err != nil {
		return session.Session{}, err
	}
	s.Scope = channel.Scope(scope)
	s.CreatedAt = unixTime(created)
	s.UpdatedAt = unixTime(updated)
	return s, nil
}

func (db *DB) GetOrCreateSession(ctx context.Context, channelID string, scope channel.Scope, peerID string) (session.Session, error) {
	s, err := scanSession(db.sql.QueryRowContext(ctx,
		`SELECT `+sessionCols+` FROM sessions WHERE channel_id = ? AND scope = ? AND peer_id = ?`,
		channelID, string(scope), peerID))
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, fmt.Errorf("storage: find session: %w", err)
	}

	now := time.Now().Unix()
	id := newID()
	_, err = db.sql.ExecContext(ctx,
		`INSERT INTO sessions (id, channel_id, scope, peer_id, epoch, created_at, updated_at) VALUES (?, ?, ?, ?, 0, ?, ?)`,
		id, channelID, string(scope), peerID, now, now)
	if err != nil {
		// A concurrent insert may have won the UNIQUE(channel_id, scope, peer_id) race.
		s2, getErr := scanSession(db.sql.QueryRowContext(ctx,
			`SELECT `+sessionCols+` FROM sessions WHERE channel_id = ? AND scope = ? AND peer_id = ?`,
			channelID, string(scope), peerID))
		if getErr == nil {
			return s2, nil
		}
		return session.Session{}, fmt.Errorf("storage: create session: %w", err)
	}
	return session.Session{
		ID:        id,
		ChannelID: channelID,
		Scope:     channel.Scope(scope),
		PeerID:    peerID,
		Epoch:     0,
		CreatedAt: unixTime(now),
		UpdatedAt: unixTime(now),
	}, nil
}

func (db *DB) FindSession(ctx context.Context, channelID string, scope channel.Scope, peerID string) (session.Session, error) {
	s, err := scanSession(db.sql.QueryRowContext(ctx,
		`SELECT `+sessionCols+` FROM sessions WHERE channel_id = ? AND scope = ? AND peer_id = ?`,
		channelID, string(scope), peerID))
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, session.ErrNotFound
	}
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: find session: %w", err)
	}
	return s, nil
}

func (db *DB) GetSession(ctx context.Context, id string) (session.Session, error) {
	s, err := scanSession(db.sql.QueryRowContext(ctx,
		`SELECT `+sessionCols+` FROM sessions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, session.ErrNotFound
	}
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: get session: %w", err)
	}
	return s, nil
}

func (db *DB) UpdateSessionModel(ctx context.Context, id, model string) error {
	res, err := db.sql.ExecContext(ctx,
		`UPDATE sessions SET model = ?, updated_at = ? WHERE id = ?`, model, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("storage: update session model: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return session.ErrNotFound
	}
	return nil
}

func (db *DB) UpdateSessionPreset(ctx context.Context, id, preset string) error {
	res, err := db.sql.ExecContext(ctx,
		`UPDATE sessions SET preset = ?, updated_at = ? WHERE id = ?`, preset, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("storage: update session preset: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return session.ErrNotFound
	}
	return nil
}

func (db *DB) ResetEpoch(ctx context.Context, id string) (session.Session, error) {
	res, err := db.sql.ExecContext(ctx,
		`UPDATE sessions SET epoch = epoch + 1, updated_at = ? WHERE id = ?`, time.Now().Unix(), id)
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: reset epoch: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return session.Session{}, session.ErrNotFound
	}
	return db.GetSession(ctx, id)
}

func (db *DB) ListSessions(ctx context.Context) ([]session.Session, error) {
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+sessionCols+` FROM sessions ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("storage: list sessions: %w", err)
	}
	defer rows.Close()
	var out []session.Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan session: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list sessions: %w", err)
	}
	return out, nil
}

func (db *DB) DeleteSession(ctx context.Context, id string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("storage: delete session: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, id); err != nil {
		return fmt.Errorf("storage: delete session messages: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id); err != nil {
		return fmt.Errorf("storage: delete session: %w", err)
	}
	return tx.Commit()
}

const messageCols = `id, channel_id, session_id, epoch, role, sender_id, sender_name, content, COALESCE(msg_id, ''), COALESCE(reply_to, ''), meta_json, compacted, created_at`

func scanMessage(sc rowScanner) (session.Message, error) {
	var m session.Message
	var created int64
	var compacted int
	if err := sc.Scan(&m.ID, &m.ChannelID, &m.SessionID, &m.Epoch, &m.Role, &m.SenderID, &m.SenderName,
		&m.Content, &m.MsgID, &m.ReplyTo, &m.MetaJSON, &compacted, &created); err != nil {
		return session.Message{}, err
	}
	m.Compacted = compacted != 0
	m.CreatedAt = unixTime(created)
	return m, nil
}

func (db *DB) AppendMessage(ctx context.Context, m session.Message) (int64, error) {
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now()
	}
	if m.MetaJSON == "" {
		m.MetaJSON = "{}"
	}
	var msgID, replyTo any
	if m.MsgID != "" {
		msgID = m.MsgID
	}
	if m.ReplyTo != "" {
		replyTo = m.ReplyTo
	}
	res, err := db.sql.ExecContext(ctx,
		`INSERT INTO messages (channel_id, session_id, epoch, role, sender_id, sender_name, content, msg_id, reply_to, meta_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ChannelID, m.SessionID, m.Epoch, m.Role, m.SenderID, m.SenderName, m.Content, msgID, replyTo, m.MetaJSON, m.CreatedAt.Unix())
	if err != nil {
		return 0, fmt.Errorf("storage: append message: %w", err)
	}
	return res.LastInsertId()
}

// RecentMessages returns up to limit messages of the given epoch in
// chronological (ascending id) order.
func (db *DB) RecentMessages(ctx context.Context, sessionID string, epoch, limit int) ([]session.Message, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+messageCols+` FROM messages WHERE session_id = ? AND epoch = ? AND compacted = 0 ORDER BY id DESC LIMIT ?`,
		sessionID, epoch, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: recent messages: %w", err)
	}
	defer rows.Close()
	var out []session.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: recent messages: %w", err)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// ListMessages returns the latest messages of a session across all epochs in
// chronological order (limit <= 0 means no limit).
func (db *DB) ListMessages(ctx context.Context, sessionID string, limit int) ([]session.Message, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+messageCols+` FROM messages WHERE session_id = ? ORDER BY id DESC LIMIT ?`,
		sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: list messages: %w", err)
	}
	defer rows.Close()
	var out []session.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list messages: %w", err)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// EpochMessages returns all active (not compacted) messages of an epoch in
// chronological order.
func (db *DB) EpochMessages(ctx context.Context, sessionID string, epoch int) ([]session.Message, error) {
	rows, err := db.sql.QueryContext(ctx,
		`SELECT `+messageCols+` FROM messages WHERE session_id = ? AND epoch = ? AND compacted = 0 ORDER BY id ASC`,
		sessionID, epoch)
	if err != nil {
		return nil, fmt.Errorf("storage: epoch messages: %w", err)
	}
	defer rows.Close()
	var out []session.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: epoch messages: %w", err)
	}
	return out, nil
}

// CompactToNewEpoch atomically marks compactedIDs as compacted in the given
// epoch, moves the remaining active messages of that epoch to epoch+1,
// advances the session epoch and appends summary as the opening role=summary
// message of the new epoch.
func (db *DB) CompactToNewEpoch(ctx context.Context, channelID, sessionID string, epoch int, compactedIDs []int64, summary string) (session.Session, error) {
	summary = strings.TrimSpace(summary)
	if len(compactedIDs) == 0 || summary == "" {
		return session.Session{}, fmt.Errorf("storage: compact session: empty input")
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: %w", err)
	}
	defer tx.Rollback()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT epoch FROM sessions WHERE id = ?`, sessionID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, session.ErrNotFound
	}
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: read epoch: %w", err)
	}
	if current != epoch {
		return session.Session{}, fmt.Errorf("storage: compact session: stale epoch %d (current %d)", epoch, current)
	}
	args := make([]any, 0, len(compactedIDs)+2)
	args = append(args, sessionID, epoch)
	placeholders := make([]string, len(compactedIDs))
	for i, id := range compactedIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE messages SET compacted = 1 WHERE session_id = ? AND epoch = ? AND compacted = 0 AND id IN (`+strings.Join(placeholders, ",")+`)`,
		args...)
	if err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: mark: %w", err)
	}
	n, _ := res.RowsAffected()
	if int(n) != len(compactedIDs) {
		return session.Session{}, fmt.Errorf("storage: compact session: marked %d of %d rows", n, len(compactedIDs))
	}
	newEpoch := epoch + 1
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages SET epoch = ? WHERE session_id = ? AND epoch = ? AND compacted = 0`,
		newEpoch, sessionID, epoch); err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: move kept: %w", err)
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO messages (channel_id, session_id, epoch, role, sender_id, sender_name, content, meta_json, compacted, created_at)
		 VALUES (?, ?, ?, 'summary', 'system', '', ?, '{}', 0, ?)`,
		channelID, sessionID, newEpoch, summary, now); err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: insert summary: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET epoch = ?, updated_at = ? WHERE id = ?`, newEpoch, now, sessionID); err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: advance epoch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return session.Session{}, fmt.Errorf("storage: compact session: %w", err)
	}
	return db.GetSession(ctx, sessionID)
}
