package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrQueueFull = errors.New("session: queue full")
	ErrClosed    = errors.New("session: manager closed")
)

const defaultMaxQueue = 20

// Job is a unit of work executed serially per session.
type Job func(ctx context.Context) error

type Options struct {
	MaxQueue int
	// MaxQueueFn, when set, returns the live per-session queue capacity for
	// newly created session queues (admin agent.max_queue changes).
	MaxQueueFn func() int
	Logger     *slog.Logger
}

type queuedJob struct {
	fn   Job
	done chan error
}

type sessionQueue struct {
	ch      chan queuedJob
	running atomic.Int32
}

// QueueStatus reports the per-session serial queue state.
type QueueStatus struct {
	Pending int
	Running int
}

func (s QueueStatus) Busy() bool { return s.Pending > 0 || s.Running > 0 }

// Manager owns the session cache, epoch/model mutations and the per-session
// serial queue. Queues are drained and in-flight jobs cancelled on Close.
type Manager struct {
	store      Store
	maxQueue   int
	maxQueueFn func() int
	log        *slog.Logger
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	mu     sync.Mutex
	closed bool
	byKey  map[string]Session
	byID   map[string]Session
	queues map[string]*sessionQueue
}

func NewManager(parent context.Context, store Store, opts Options) *Manager {
	if parent == nil {
		parent = context.Background()
	}
	if opts.MaxQueue <= 0 {
		opts.MaxQueue = defaultMaxQueue
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(parent)
	return &Manager{
		store:      store,
		maxQueue:   opts.MaxQueue,
		maxQueueFn: opts.MaxQueueFn,
		log:        opts.Logger,
		ctx:        ctx,
		cancel:     cancel,
		byKey:      make(map[string]Session),
		byID:       make(map[string]Session),
		queues:     make(map[string]*sessionQueue),
	}
}

// Close stops accepting jobs, cancels in-flight jobs and waits for workers.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	m.wg.Wait()
}

func (m *Manager) putCache(s Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byKey[s.Key().String()] = s
	m.byID[s.ID] = s
}

func (m *Manager) cachedByKey(key string) (Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.byKey[key]
	return s, ok
}

func (m *Manager) cachedByID(id string) (Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.byID[id]
	return s, ok
}

// GetOrCreate resolves the session for key, creating it on first use.
func (m *Manager) GetOrCreate(ctx context.Context, key Key) (Session, error) {
	if key.ChannelID == "" || key.Scope == "" || key.PeerID == "" {
		return Session{}, fmt.Errorf("session: invalid key %q", key.String())
	}
	ks := key.String()
	if s, ok := m.cachedByKey(ks); ok {
		return s, nil
	}
	s, err := m.store.GetOrCreateSession(ctx, key.ChannelID, key.Scope, key.PeerID)
	if err != nil {
		return Session{}, err
	}
	m.putCache(s)
	return s, nil
}

// Get resolves an existing session by key; missing sessions return ErrNotFound.
func (m *Manager) Get(ctx context.Context, key Key) (Session, error) {
	ks := key.String()
	if s, ok := m.cachedByKey(ks); ok {
		return s, nil
	}
	s, err := m.store.FindSession(ctx, key.ChannelID, key.Scope, key.PeerID)
	if err != nil {
		return Session{}, err
	}
	m.putCache(s)
	return s, nil
}

// GetByID resolves an existing session by its id.
func (m *Manager) GetByID(ctx context.Context, id string) (Session, error) {
	if s, ok := m.cachedByID(id); ok {
		return s, nil
	}
	s, err := m.store.GetSession(ctx, id)
	if err != nil {
		return Session{}, err
	}
	m.putCache(s)
	return s, nil
}

// ResetEpoch advances the session's context pointer (/new): later context is
// assembled only from messages of the new epoch.
func (m *Manager) ResetEpoch(ctx context.Context, key Key) (Session, error) {
	s, err := m.GetOrCreate(ctx, key)
	if err != nil {
		return Session{}, err
	}
	updated, err := m.store.ResetEpoch(ctx, s.ID)
	if err != nil {
		return Session{}, err
	}
	m.putCache(updated)
	return updated, nil
}

// SetEpoch refreshes the cached session's epoch after runtime compaction has
// already advanced the persisted row, so later lookups use the new epoch.
func (m *Manager) SetEpoch(id string, epoch int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.byID[id]
	if !ok {
		return
	}
	s.Epoch = epoch
	m.byID[id] = s
	m.byKey[s.Key().String()] = s
}

// SetModel stores a per-session model override (empty string clears it).
func (m *Manager) SetModel(ctx context.Context, key Key, model string) (Session, error) {
	s, err := m.GetOrCreate(ctx, key)
	if err != nil {
		return Session{}, err
	}
	if err := m.store.UpdateSessionModel(ctx, s.ID, model); err != nil {
		return Session{}, err
	}
	s.Model = model
	s.UpdatedAt = time.Now()
	if fresh, err := m.store.GetSession(ctx, s.ID); err == nil {
		s = fresh
	}
	m.putCache(s)
	return s, nil
}

// SetPreset stores a per-session preset override.
func (m *Manager) SetPreset(ctx context.Context, key Key, preset string) (Session, error) {
	s, err := m.GetOrCreate(ctx, key)
	if err != nil {
		return Session{}, err
	}
	if err := m.store.UpdateSessionPreset(ctx, s.ID, preset); err != nil {
		return Session{}, err
	}
	s.Preset = preset
	s.UpdatedAt = time.Now()
	if fresh, err := m.store.GetSession(ctx, s.ID); err == nil {
		s = fresh
	}
	m.putCache(s)
	return s, nil
}

// Delete removes a session, its transcript and its cache entries.
func (m *Manager) Delete(ctx context.Context, id string) error {
	s, _ := m.cachedByID(id)
	if err := m.store.DeleteSession(ctx, id); err != nil {
		return err
	}
	m.mu.Lock()
	if s.ID != "" {
		delete(m.byKey, s.Key().String())
	}
	delete(m.byID, id)
	m.mu.Unlock()
	return nil
}

// List returns all sessions from the store (most recently updated first).
func (m *Manager) List(ctx context.Context) ([]Session, error) {
	list, err := m.store.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		m.putCache(s)
	}
	return list, nil
}

// Submit enqueues an asynchronous job on the session's serial queue.
func (m *Manager) Submit(sessionID string, fn Job) error {
	return m.enqueue(sessionID, queuedJob{fn: fn})
}

// SubmitWait enqueues a job and waits for its completion or ctx cancellation.
func (m *Manager) SubmitWait(ctx context.Context, sessionID string, fn Job) error {
	done := make(chan error, 1)
	if err := m.enqueue(sessionID, queuedJob{fn: fn, done: done}); err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) enqueue(sessionID string, j queuedJob) error {
	if sessionID == "" {
		return errors.New("session: empty session id")
	}
	if j.fn == nil {
		return errors.New("session: nil job")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.ctx.Err() != nil {
		return ErrClosed
	}
	q := m.queues[sessionID]
	if q == nil {
		limit := m.maxQueue
		if m.maxQueueFn != nil {
			if n := m.maxQueueFn(); n > 0 {
				limit = n
			}
		}
		q = &sessionQueue{ch: make(chan queuedJob, limit)}
		m.queues[sessionID] = q
		m.wg.Add(1)
		go m.runQueue(q)
	}
	select {
	case q.ch <- j:
		return nil
	default:
		return ErrQueueFull
	}
}

func (m *Manager) runQueue(q *sessionQueue) {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			m.drainQueue(q)
			return
		default:
		}
		select {
		case <-m.ctx.Done():
			m.drainQueue(q)
			return
		case j := <-q.ch:
			if err := m.ctx.Err(); err != nil {
				if j.done != nil {
					j.done <- err
				}
				m.drainQueue(q)
				return
			}
			q.running.Store(1)
			err := j.fn(m.ctx)
			q.running.Store(0)
			if err != nil && m.ctx.Err() == nil {
				m.log.Warn("session job failed", "err", err)
			}
			if j.done != nil {
				j.done <- err
			}
		}
	}
}

func (m *Manager) drainQueue(q *sessionQueue) {
	for {
		select {
		case j := <-q.ch:
			if j.done != nil {
				j.done <- m.ctx.Err()
			}
		default:
			return
		}
	}
}

// QueueStatus reports pending/running jobs for a session.
func (m *Manager) QueueStatus(sessionID string) QueueStatus {
	m.mu.Lock()
	q := m.queues[sessionID]
	m.mu.Unlock()
	if q == nil {
		return QueueStatus{}
	}
	return QueueStatus{Pending: len(q.ch), Running: int(q.running.Load())}
}
