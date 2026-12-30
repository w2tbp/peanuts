package schedule

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

type memStore struct {
	mu   sync.Mutex
	jobs map[string]Job
	seq  int
}

func newMemStore(jobs ...Job) *memStore {
	s := &memStore{jobs: make(map[string]Job)}
	for _, j := range jobs {
		s.jobs[j.ID] = j
	}
	return s
}

func (s *memStore) ListJobs(ctx context.Context) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *memStore) GetJob(ctx context.Context, id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return j, nil
}

func (s *memStore) CreateJob(ctx context.Context, j Job) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.ID == "" {
		s.seq++
		j.ID = "job-" + string(rune('0'+s.seq))
	}
	s.jobs[j.ID] = j
	return j, nil
}

func (s *memStore) UpdateJob(ctx context.Context, j Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[j.ID]; !ok {
		return ErrNotFound
	}
	s.jobs[j.ID] = j
	return nil
}

func (s *memStore) DeleteJob(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[id]; !ok {
		return ErrNotFound
	}
	delete(s.jobs, id)
	return nil
}

func (s *memStore) UpdateJobRun(ctx context.Context, id string, lastRunAt, nextRunAt *time.Time, enabled bool, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ErrNotFound
	}
	j.LastRunAt = lastRunAt
	j.NextRunAt = nextRunAt
	j.Enabled = enabled
	j.UpdatedAt = updatedAt
	s.jobs[id] = j
	return nil
}

func TestSchedulerCreateValidationAndNext(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)
	store := newMemStore()
	s := NewScheduler(SchedulerOptions{Store: store, Now: func() time.Time { return now }})
	ctx := context.Background()
	target := &Target{ChannelID: "qq-main", Scope: "group", PeerID: "g1"}

	// interval enabled → next = now + every
	job, err := s.Create(ctx, KindDigest, JobSpec{Trigger: TriggerInterval, Every: "1h", Target: target}, true)
	if err != nil {
		t.Fatalf("Create interval: %v", err)
	}
	if job.ID == "" || job.NextRunAt == nil || !job.NextRunAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("interval job = %+v", job)
	}

	// cron enabled → next matching minute
	at := "2026-12-31T12:30:00+08:00"
	atTime, _ := time.Parse(time.RFC3339, at)
	once, err := s.Create(ctx, KindConsolidate, JobSpec{Trigger: TriggerOnce, At: at}, true)
	if err != nil {
		t.Fatalf("Create once: %v", err)
	}
	if once.NextRunAt == nil || !once.NextRunAt.Equal(atTime) {
		t.Fatalf("once next = %v, want %v", once.NextRunAt, atTime)
	}
	cronJob, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerCron, Cron: "*/5 * * * *"}, true)
	if err != nil {
		t.Fatalf("Create cron: %v", err)
	}
	if cronJob.NextRunAt == nil || !cronJob.NextRunAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("cron next = %v", cronJob.NextRunAt)
	}

	// disabled interval keeps next nil
	disabled, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerInterval, Every: "10m"}, false)
	if err != nil {
		t.Fatalf("Create disabled: %v", err)
	}
	if disabled.NextRunAt != nil || disabled.Enabled {
		t.Fatalf("disabled job = %+v", disabled)
	}

	// validation failures
	if _, err := s.Create(ctx, KindProactive, JobSpec{Trigger: TriggerInterval, Every: "1h"}, true); !IsInvalid(err) {
		t.Fatalf("proactive without target err = %v", err)
	}
	if _, err := s.Create(ctx, KindProactive, JobSpec{Trigger: TriggerInterval, Every: "1h", Target: target, Occasion: "bogus"}, true); !IsInvalid(err) {
		t.Fatalf("bad occasion err = %v", err)
	}
	if _, err := s.Create(ctx, KindDigest, JobSpec{Trigger: TriggerInterval, Every: "1h"}, true); !IsInvalid(err) {
		t.Fatalf("digest without target err = %v", err)
	}
	if _, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerInterval, Every: "500ms"}, true); !IsInvalid(err) {
		t.Fatalf("short interval err = %v", err)
	}
	if _, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerCron, Cron: "bogus"}, true); !IsInvalid(err) {
		t.Fatalf("bad cron err = %v", err)
	}
	if _, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerOnce, At: "2026-12-31T09:00:00+08:00"}, true); !IsInvalid(err) {
		t.Fatalf("past once enabled err = %v", err)
	}
	if _, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerOnce, At: "not-a-time"}, true); !IsInvalid(err) {
		t.Fatalf("bad once time err = %v", err)
	}
	if _, err := s.Create(ctx, "nope", JobSpec{Trigger: TriggerInterval, Every: "1h"}, true); !IsInvalid(err) {
		t.Fatalf("unknown kind err = %v", err)
	}
}

func TestSchedulerTickFiresDueAndAdvances(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)
	due := now.Add(-time.Second)
	later := now.Add(5 * time.Minute)
	store := newMemStore(
		Job{ID: "a-interval", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: true, NextRunAt: &due, CreatedAt: due, UpdatedAt: due},
		Job{ID: "b-later", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: true, NextRunAt: &later, CreatedAt: due, UpdatedAt: due},
		Job{ID: "c-disabled", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: false, NextRunAt: &due, CreatedAt: due, UpdatedAt: due},
		Job{ID: "d-once", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerOnce, At: "2026-12-31T10:00:00+08:00"}, Enabled: true, NextRunAt: &due, CreatedAt: due, UpdatedAt: due},
		Job{ID: "e-recover", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "2h"}, Enabled: true, CreatedAt: due, UpdatedAt: due},
	)

	ran := make(chan string, 4)
	s := NewScheduler(SchedulerOptions{
		Store: store,
		Now:   func() time.Time { return now },
		Runners: map[string]Runner{
			KindCleanup: func(ctx context.Context, job Job, spec JobSpec) (string, error) {
				ran <- job.ID
				return "ok", nil
			},
		},
	})
	s.Tick(context.Background())

	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case id := <-ran:
			got[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for job, got %v", got)
		}
	}
	if !got["a-interval"] || !got["d-once"] || len(got) != 2 {
		t.Fatalf("ran jobs = %v", got)
	}
	// Background goroutines release inflight after runner returns; wait until cleared.
	waitInflightClear(t, s, "a-interval", "d-once")

	a, _ := store.GetJob(context.Background(), "a-interval")
	if a.LastRunAt == nil || !a.LastRunAt.Equal(now) || a.NextRunAt == nil || !a.NextRunAt.Equal(now.Add(time.Hour)) || !a.Enabled {
		t.Fatalf("interval after tick = %+v", a)
	}
	d, _ := store.GetJob(context.Background(), "d-once")
	if d.Enabled || d.NextRunAt != nil || d.LastRunAt == nil {
		t.Fatalf("once after tick = %+v", d)
	}
	b, _ := store.GetJob(context.Background(), "b-later")
	if b.LastRunAt != nil || b.NextRunAt == nil || !b.NextRunAt.Equal(later) {
		t.Fatalf("future job changed = %+v", b)
	}
	c, _ := store.GetJob(context.Background(), "c-disabled")
	if c.LastRunAt != nil {
		t.Fatalf("disabled job ran: %+v", c)
	}
	e, _ := store.GetJob(context.Background(), "e-recover")
	if e.LastRunAt != nil || e.NextRunAt == nil || !e.NextRunAt.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("recovery job = %+v", e)
	}
}

func waitInflightClear(t *testing.T, s *Scheduler, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		busy := false
		for _, id := range ids {
			if s.inflight[id] {
				busy = true
			}
		}
		s.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("jobs still inflight: %v", ids)
}

func TestSchedulerRunNow(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)
	next := now.Add(time.Hour)
	store := newMemStore(
		Job{ID: "j1", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: false, NextRunAt: &next, CreatedAt: now, UpdatedAt: now},
		Job{ID: "j2", Kind: KindCleanup, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: true, CreatedAt: now, UpdatedAt: now},
		Job{ID: "j3", Kind: KindDigest, Spec: JobSpec{Trigger: TriggerInterval, Every: "1h"}, Enabled: true, CreatedAt: now, UpdatedAt: now},
	)
	var hook func(job Job, spec JobSpec) (string, error)
	s := NewScheduler(SchedulerOptions{
		Store: store,
		Now:   func() time.Time { return now },
		Runners: map[string]Runner{
			KindCleanup: func(ctx context.Context, job Job, spec JobSpec) (string, error) {
				if hook != nil {
					return hook(job, spec)
				}
				return "cleaned", nil
			},
		},
	})
	ctx := context.Background()

	res, err := s.RunNow(ctx, "j1")
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if res.JobID != "j1" || res.Kind != KindCleanup || res.Summary != "cleaned" || res.Error != "" || !res.RanAt.Equal(now) {
		t.Fatalf("result = %+v", res)
	}
	j1, _ := store.GetJob(ctx, "j1")
	if j1.Enabled || j1.NextRunAt == nil || !j1.NextRunAt.Equal(next) || j1.LastRunAt == nil || !j1.LastRunAt.Equal(now) {
		t.Fatalf("j1 after RunNow = %+v", j1)
	}

	// runner error is reported in the result
	hook = func(job Job, spec JobSpec) (string, error) { return "partial", errors.New("boom") }
	res, err = s.RunNow(ctx, "j2")
	if err != nil {
		t.Fatalf("RunNow j2: %v", err)
	}
	if res.Summary != "partial" || res.Error != "boom" {
		t.Fatalf("error result = %+v", res)
	}
	hook = nil

	// unknown job / missing runner
	if _, err := s.RunNow(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	res, err = s.RunNow(ctx, "j3")
	if err != nil {
		t.Fatalf("RunNow j3: %v", err)
	}
	if res.Error == "" {
		t.Fatalf("missing runner should surface error: %+v", res)
	}

	// busy guard: second concurrent RunNow returns ErrBusy
	started := make(chan struct{})
	unblock := make(chan struct{})
	hook = func(job Job, spec JobSpec) (string, error) {
		close(started)
		<-unblock
		return "slow", nil
	}
	done := make(chan RunResult, 1)
	go func() {
		r, _ := s.RunNow(ctx, "j2")
		done <- r
	}()
	<-started
	if _, err := s.RunNow(ctx, "j2"); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent RunNow err = %v", err)
	}
	close(unblock)
	if r := <-done; r.Summary != "slow" {
		t.Fatalf("slow result = %+v", r)
	}
}

func TestSchedulerUpdateDelete(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)
	store := newMemStore()
	s := NewScheduler(SchedulerOptions{Store: store, Now: func() time.Time { return now }})
	ctx := context.Background()

	job, err := s.Create(ctx, KindCleanup, JobSpec{Trigger: TriggerInterval, Every: "1h"}, true)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	updated, err := s.Update(ctx, job.ID, KindCleanup, JobSpec{Trigger: TriggerCron, Cron: "0 4 * * *"}, true)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(time.Date(2026, 12, 31, 4, 0, 0, 0, time.Local).AddDate(0, 0, 1)) {
		t.Fatalf("updated next = %v", updated.NextRunAt)
	}
	disabled, err := s.Update(ctx, job.ID, KindCleanup, JobSpec{Trigger: TriggerCron, Cron: "0 4 * * *"}, false)
	if err != nil {
		t.Fatalf("Update disable: %v", err)
	}
	if disabled.Enabled || disabled.NextRunAt != nil {
		t.Fatalf("disabled update = %+v", disabled)
	}
	if _, err := s.Update(ctx, "missing", KindCleanup, JobSpec{Trigger: TriggerInterval, Every: "1h"}, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing err = %v", err)
	}
	if err := s.Delete(ctx, job.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s.Delete(ctx, job.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
}
