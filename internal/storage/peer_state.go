package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"peanuts/internal/schedule"
)

var _ schedule.StateStore = (*DB)(nil)

func peerRefArgs(ref schedule.Ref) (string, string, string) {
	return ref.ChannelID, string(ref.Scope), ref.PeerID
}

func (db *DB) GetPeerState(ctx context.Context, ref schedule.Ref) (schedule.PeerState, error) {
	state := schedule.PeerState{Ref: ref, Rhythm: schedule.RhythmNormal}
	channelID, scope, peerID := peerRefArgs(ref)
	var lastUser, lastBot, lastGoodnight, lastProactive, silentUntil sql.NullInt64
	var updated int64
	err := db.sql.QueryRowContext(ctx,
		`SELECT last_user_at, last_bot_at, last_goodnight_at, last_proactive_at, silent_until, rhythm, updated_at
		 FROM peer_state WHERE channel_id = ? AND scope = ? AND peer_id = ?`,
		channelID, scope, peerID).Scan(&lastUser, &lastBot, &lastGoodnight, &lastProactive, &silentUntil, &state.Rhythm, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return schedule.PeerState{}, fmt.Errorf("storage: get peer state: %w", err)
	}
	state.LastUserAt = nullUnixTime(lastUser)
	state.LastBotAt = nullUnixTime(lastBot)
	state.LastGoodnightAt = nullUnixTime(lastGoodnight)
	state.LastProactiveAt = nullUnixTime(lastProactive)
	state.SilentUntil = nullUnixTime(silentUntil)
	if state.Rhythm == "" {
		state.Rhythm = schedule.RhythmNormal
	}
	state.UpdatedAt = unixTime(updated)
	return state, nil
}

func nullUnixTime(n sql.NullInt64) time.Time {
	if !n.Valid || n.Int64 == 0 {
		return time.Time{}
	}
	return unixTime(n.Int64)
}

func (db *DB) MarkUserActive(ctx context.Context, ref schedule.Ref, at time.Time) error {
	if at.IsZero() {
		at = time.Now()
	}
	channelID, scope, peerID := peerRefArgs(ref)
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO peer_state (channel_id, scope, peer_id, last_user_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
		   last_user_at = CASE WHEN peer_state.last_user_at IS NULL OR peer_state.last_user_at < excluded.last_user_at
		     THEN excluded.last_user_at ELSE peer_state.last_user_at END,
		   updated_at = excluded.updated_at`,
		channelID, scope, peerID, at.Unix(), at.Unix())
	if err != nil {
		return fmt.Errorf("storage: mark user active: %w", err)
	}
	return nil
}

func (db *DB) MarkBotActive(ctx context.Context, ref schedule.Ref, at time.Time, goodnight bool) error {
	if at.IsZero() {
		at = time.Now()
	}
	channelID, scope, peerID := peerRefArgs(ref)
	var err error
	if goodnight {
		_, err = db.sql.ExecContext(ctx,
			`INSERT INTO peer_state (channel_id, scope, peer_id, last_bot_at, last_goodnight_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
			   last_bot_at = CASE WHEN peer_state.last_bot_at IS NULL OR peer_state.last_bot_at < excluded.last_bot_at
			     THEN excluded.last_bot_at ELSE peer_state.last_bot_at END,
			   last_goodnight_at = CASE WHEN peer_state.last_goodnight_at IS NULL OR peer_state.last_goodnight_at < excluded.last_goodnight_at
			     THEN excluded.last_goodnight_at ELSE peer_state.last_goodnight_at END,
			   updated_at = excluded.updated_at`,
			channelID, scope, peerID, at.Unix(), at.Unix(), at.Unix())
	} else {
		_, err = db.sql.ExecContext(ctx,
			`INSERT INTO peer_state (channel_id, scope, peer_id, last_bot_at, updated_at) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
			   last_bot_at = CASE WHEN peer_state.last_bot_at IS NULL OR peer_state.last_bot_at < excluded.last_bot_at
			     THEN excluded.last_bot_at ELSE peer_state.last_bot_at END,
			   updated_at = excluded.updated_at`,
			channelID, scope, peerID, at.Unix(), at.Unix())
	}
	if err != nil {
		return fmt.Errorf("storage: mark bot active: %w", err)
	}
	return nil
}

func (db *DB) SetSilentUntil(ctx context.Context, ref schedule.Ref, until time.Time) error {
	channelID, scope, peerID := peerRefArgs(ref)
	now := time.Now().Unix()
	var value any
	if !until.IsZero() {
		value = until.Unix()
	}
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO peer_state (channel_id, scope, peer_id, silent_until, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
		   silent_until = excluded.silent_until,
		   updated_at = excluded.updated_at`,
		channelID, scope, peerID, value, now)
	if err != nil {
		return fmt.Errorf("storage: set silent until: %w", err)
	}
	return nil
}

func (db *DB) SetRhythm(ctx context.Context, ref schedule.Ref, rhythm string) error {
	if !schedule.ValidRhythm(rhythm) {
		return fmt.Errorf("storage: invalid rhythm %q", rhythm)
	}
	channelID, scope, peerID := peerRefArgs(ref)
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO peer_state (channel_id, scope, peer_id, rhythm, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
		   rhythm = excluded.rhythm,
		   updated_at = excluded.updated_at`,
		channelID, scope, peerID, rhythm, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("storage: set rhythm: %w", err)
	}
	return nil
}

func (db *DB) CountProactiveSince(ctx context.Context, ref schedule.Ref, since time.Time) (int, error) {
	channelID, scope, peerID := peerRefArgs(ref)
	var n int
	err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM proactive_log
		 WHERE channel_id = ? AND scope = ? AND peer_id = ? AND spoke = 1 AND created_at >= ?`,
		channelID, scope, peerID, since.Unix()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("storage: count proactive: %w", err)
	}
	return n, nil
}

func (db *DB) RecordProactive(ctx context.Context, ref schedule.Ref, at time.Time, opportunity string, spoke bool) error {
	if at.IsZero() {
		at = time.Now()
	}
	channelID, scope, peerID := peerRefArgs(ref)
	spokeInt := 0
	if spoke {
		spokeInt = 1
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("storage: record proactive: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO proactive_log (channel_id, scope, peer_id, opportunity, spoke, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		channelID, scope, peerID, opportunity, spokeInt, at.Unix()); err != nil {
		return fmt.Errorf("storage: insert proactive log: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO peer_state (channel_id, scope, peer_id, last_proactive_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, scope, peer_id) DO UPDATE SET
		   last_proactive_at = CASE WHEN peer_state.last_proactive_at IS NULL OR peer_state.last_proactive_at < excluded.last_proactive_at
		     THEN excluded.last_proactive_at ELSE peer_state.last_proactive_at END,
		   updated_at = excluded.updated_at`,
		channelID, scope, peerID, at.Unix(), at.Unix()); err != nil {
		return fmt.Errorf("storage: update peer proactive time: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit proactive record: %w", err)
	}
	return nil
}
