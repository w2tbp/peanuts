package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"peanuts/internal/schedule"
)

var _ schedule.Store = (*DB)(nil)

const jobCols = `id, kind, spec_json, enabled, last_run_at, next_run_at, created_at, updated_at`

func nullTime(n sql.NullInt64) *time.Time {
	if !n.Valid || n.Int64 == 0 {
		return nil
	}
	t := unixTime(n.Int64)
	return &t
}

func nullableUnix(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.Unix()
}

func scanJob(sc rowScanner) (schedule.Job, error) {
	var j schedule.Job
	var specJSON string
	var enabled int
	var lastRun, nextRun sql.NullInt64
	var created, updated int64
	if err := sc.Scan(&j.ID, &j.Kind, &specJSON, &enabled, &lastRun, &nextRun, &created, &updated); err != nil {
		return schedule.Job{}, err
	}
	if err := json.Unmarshal([]byte(specJSON), &j.Spec); err != nil {
		return schedule.Job{}, fmt.Errorf("storage: decode job spec: %w", err)
	}
	j.Enabled = enabled != 0
	j.LastRunAt = nullTime(lastRun)
	j.NextRunAt = nullTime(nextRun)
	j.CreatedAt = unixTime(created)
	j.UpdatedAt = unixTime(updated)
	return j, nil
}

func (db *DB) ListJobs(ctx context.Context) ([]schedule.Job, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("storage: list jobs: %w", err)
	}
	defer rows.Close()
	var out []schedule.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan job: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list jobs: %w", err)
	}
	return out, nil
}

func (db *DB) GetJob(ctx context.Context, id string) (schedule.Job, error) {
	j, err := scanJob(db.sql.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return schedule.Job{}, schedule.ErrNotFound
	}
	if err != nil {
		return schedule.Job{}, fmt.Errorf("storage: get job: %w", err)
	}
	return j, nil
}

func (db *DB) CreateJob(ctx context.Context, j schedule.Job) (schedule.Job, error) {
	if j.ID == "" {
		j.ID = newID()
	}
	now := time.Now().Unix()
	if j.CreatedAt.IsZero() {
		j.CreatedAt = unixTime(now)
	}
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = j.CreatedAt
	}
	specJSON, err := json.Marshal(j.Spec)
	if err != nil {
		return schedule.Job{}, fmt.Errorf("storage: encode job spec: %w", err)
	}
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	if _, err := db.sql.ExecContext(ctx,
		`INSERT INTO jobs (id, kind, spec_json, enabled, last_run_at, next_run_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Kind, string(specJSON), enabled, nullableUnix(j.LastRunAt), nullableUnix(j.NextRunAt), j.CreatedAt.Unix(), j.UpdatedAt.Unix()); err != nil {
		return schedule.Job{}, fmt.Errorf("storage: create job: %w", err)
	}
	return j, nil
}

func (db *DB) UpdateJob(ctx context.Context, j schedule.Job) error {
	specJSON, err := json.Marshal(j.Spec)
	if err != nil {
		return fmt.Errorf("storage: encode job spec: %w", err)
	}
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	res, err := db.sql.ExecContext(ctx,
		`UPDATE jobs SET kind = ?, spec_json = ?, enabled = ?, next_run_at = ?, updated_at = ? WHERE id = ?`,
		j.Kind, string(specJSON), enabled, nullableUnix(j.NextRunAt), j.UpdatedAt.Unix(), j.ID)
	if err != nil {
		return fmt.Errorf("storage: update job: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return schedule.ErrNotFound
	}
	return nil
}

func (db *DB) UpdateJobRun(ctx context.Context, id string, lastRunAt, nextRunAt *time.Time, enabled bool, updatedAt time.Time) error {
	en := 0
	if enabled {
		en = 1
	}
	res, err := db.sql.ExecContext(ctx,
		`UPDATE jobs SET last_run_at = ?, next_run_at = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		nullableUnix(lastRunAt), nullableUnix(nextRunAt), en, updatedAt.Unix(), id)
	if err != nil {
		return fmt.Errorf("storage: update job run: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return schedule.ErrNotFound
	}
	return nil
}

func (db *DB) DeleteJob(ctx context.Context, id string) error {
	res, err := db.sql.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("storage: delete job: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return schedule.ErrNotFound
	}
	return nil
}
