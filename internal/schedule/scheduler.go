package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Runner executes one job kind and returns a short human-readable summary.
type Runner func(ctx context.Context, job Job, spec JobSpec) (summary string, err error)

// RunResult is the outcome of a manual or scheduled execution.
type RunResult struct {
	JobID   string    `json:"job_id"`
	Kind    string    `json:"kind"`
	Summary string    `json:"summary"`
	Error   string    `json:"error,omitempty"`
	RanAt   time.Time `json:"ran_at"`
}

// SchedulerOptions wires a Scheduler.
type SchedulerOptions struct {
	Store        Store
	Runners      map[string]Runner
	Now          func() time.Time
	TickInterval time.Duration
	Logger       *slog.Logger
}

// Scheduler drives once/interval/cron jobs using the jobs table for recovery.
type Scheduler struct {
	store   Store
	runners map[string]Runner
	now     func() time.Time
	tick    time.Duration
	log     *slog.Logger

	mu       sync.Mutex
	inflight map[string]bool
	wake     chan struct{}
	wg       sync.WaitGroup
}

const defaultTickInterval = 30 * time.Second

func NewScheduler(opts SchedulerOptions) *Scheduler {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	tick := opts.TickInterval
	if tick <= 0 {
		tick = defaultTickInterval
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	runners := make(map[string]Runner, len(opts.Runners))
	for k, r := range opts.Runners {
		if r != nil {
			runners[k] = r
		}
	}
	return &Scheduler{
		store:    opts.Store,
		runners:  runners,
		now:      now,
		tick:     tick,
		log:      log,
		inflight: make(map[string]bool),
		wake:     make(chan struct{}, 1),
	}
}

// Run ticks until ctx is cancelled, then waits for background jobs to finish.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return
		case <-ticker.C:
			s.Tick(ctx)
		case <-s.wake:
			s.Tick(ctx)
		}
	}
}

func (s *Scheduler) notifyWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Tick claims and launches all due enabled jobs. Jobs with no next_run_at yet
// (e.g. first start after an import) are initialized without firing.
func (s *Scheduler) Tick(ctx context.Context) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		s.log.Warn("schedule: list jobs failed", "err", err)
		return
	}
	now := s.now()
	for _, job := range jobs {
		if !job.Enabled {
			continue
		}
		if job.NextRunAt == nil {
			next, err := job.Spec.Next(now)
			if err != nil {
				s.log.Warn("schedule: compute next run failed", "job", job.ID, "kind", job.Kind, "err", err)
				continue
			}
			enabled := next != nil
			if err := s.store.UpdateJobRun(ctx, job.ID, job.LastRunAt, next, enabled, now); err != nil {
				s.log.Warn("schedule: initialize next run failed", "job", job.ID, "err", err)
			}
			continue
		}
		if job.NextRunAt.After(now) {
			continue
		}
		if !s.claim(job.ID) {
			continue
		}
		next, err := job.Spec.Next(now)
		if err != nil {
			s.release(job.ID)
			s.log.Warn("schedule: compute next run failed", "job", job.ID, "kind", job.Kind, "err", err)
			continue
		}
		enabled := next != nil
		lastRun := now
		if err := s.store.UpdateJobRun(ctx, job.ID, &lastRun, next, enabled, now); err != nil {
			s.release(job.ID)
			s.log.Warn("schedule: advance job failed", "job", job.ID, "err", err)
			continue
		}
		s.wg.Add(1)
		go func(j Job) {
			defer s.wg.Done()
			defer s.release(j.ID)
			summary, runErr := s.execute(ctx, j)
			if runErr != nil {
				s.log.Warn("schedule: job failed", "job", j.ID, "kind", j.Kind, "summary", summary, "err", runErr)
				return
			}
			s.log.Info("schedule: job finished", "job", j.ID, "kind", j.Kind, "summary", summary)
		}(job)
	}
}

func (s *Scheduler) claim(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] {
		return false
	}
	s.inflight[id] = true
	return true
}

func (s *Scheduler) release(id string) {
	s.mu.Lock()
	delete(s.inflight, id)
	s.mu.Unlock()
}

func (s *Scheduler) execute(ctx context.Context, job Job) (string, error) {
	runner, ok := s.runners[job.Kind]
	if !ok {
		return "", fmt.Errorf("schedule: no runner registered for kind %q", job.Kind)
	}
	return runner(ctx, job, job.Spec)
}

// List returns all jobs.
func (s *Scheduler) List(ctx context.Context) ([]Job, error) {
	return s.store.ListJobs(ctx)
}

// Get returns one job.
func (s *Scheduler) Get(ctx context.Context, id string) (Job, error) {
	return s.store.GetJob(ctx, id)
}

// Create validates and persists a new job.
func (s *Scheduler) Create(ctx context.Context, kind string, spec JobSpec, enabled bool) (Job, error) {
	if err := spec.Validate(kind); err != nil {
		return Job{}, err
	}
	now := s.now()
	var next *time.Time
	if enabled {
		n, err := spec.Next(now)
		if err != nil {
			return Job{}, err
		}
		if n == nil {
			return Job{}, invalidf("一次性任务的执行时间必须晚于当前时间")
		}
		next = n
	}
	job := Job{
		Kind:      kind,
		Spec:      spec,
		Enabled:   enabled,
		NextRunAt: next,
		CreatedAt: now,
		UpdatedAt: now,
	}
	created, err := s.store.CreateJob(ctx, job)
	if err != nil {
		return Job{}, err
	}
	s.notifyWake()
	return created, nil
}

// Update validates and replaces a job's kind/spec/enabled state.
func (s *Scheduler) Update(ctx context.Context, id string, kind string, spec JobSpec, enabled bool) (Job, error) {
	existing, err := s.store.GetJob(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if err := spec.Validate(kind); err != nil {
		return Job{}, err
	}
	now := s.now()
	var next *time.Time
	if enabled {
		n, err := spec.Next(now)
		if err != nil {
			return Job{}, err
		}
		if n == nil {
			return Job{}, invalidf("一次性任务的执行时间必须晚于当前时间")
		}
		next = n
	}
	job := existing
	job.Kind = kind
	job.Spec = spec
	job.Enabled = enabled
	job.NextRunAt = next
	job.UpdatedAt = now
	if err := s.store.UpdateJob(ctx, job); err != nil {
		return Job{}, err
	}
	s.notifyWake()
	return job, nil
}

// Delete removes a job.
func (s *Scheduler) Delete(ctx context.Context, id string) error {
	if err := s.store.DeleteJob(ctx, id); err != nil {
		return err
	}
	s.notifyWake()
	return nil
}

// RunNow executes a job synchronously, including disabled jobs, without
// changing its enabled state or next run time.
func (s *Scheduler) RunNow(ctx context.Context, id string) (RunResult, error) {
	job, err := s.store.GetJob(ctx, id)
	if err != nil {
		return RunResult{}, err
	}
	if !s.claim(id) {
		return RunResult{}, ErrBusy
	}
	defer s.release(id)

	ranAt := s.now()
	summary, runErr := s.execute(ctx, job)
	res := RunResult{JobID: job.ID, Kind: job.Kind, Summary: summary, RanAt: ranAt}
	if runErr != nil {
		res.Error = runErr.Error()
	}
	updatedAt := s.now()
	if err := s.store.UpdateJobRun(ctx, job.ID, &ranAt, job.NextRunAt, job.Enabled, updatedAt); err != nil && res.Error == "" {
		res.Error = err.Error()
	}
	return res, nil
}
