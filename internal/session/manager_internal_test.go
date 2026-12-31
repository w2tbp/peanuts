package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/channel"
)

type stubStore struct {
	mu       sync.Mutex
	gets     int
	sessions map[string]Session
}

func (s *stubStore) GetOrCreateSession(_ context.Context, channelID string, scope channel.Scope, peerID string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	sess, ok := s.sessions[peerID]
	if !ok {
		sess = Session{
			ID:        "s-" + peerID,
			ChannelID: channelID,
			Scope:     scope,
			PeerID:    peerID,
			CreatedAt: time.Unix(1, 0),
			UpdatedAt: time.Unix(1, 0),
		}
		if s.sessions == nil {
			s.sessions = map[string]Session{}
		}
		s.sessions[peerID] = sess
	}
	return sess, nil
}

func (s *stubStore) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets
}

func (s *stubStore) FindSession(context.Context, string, channel.Scope, string) (Session, error) {
	return Session{}, ErrNotFound
}
func (s *stubStore) GetSession(_ context.Context, id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	for _, sess := range s.sessions {
		if sess.ID == id {
			return sess, nil
		}
	}
	return Session{}, ErrNotFound
}
func (s *stubStore) UpdateSessionModel(context.Context, string, string) error  { return nil }
func (s *stubStore) UpdateSessionPreset(context.Context, string, string) error { return nil }
func (s *stubStore) ResetEpoch(context.Context, string) (Session, error)       { return Session{}, nil }
func (s *stubStore) ListSessions(context.Context) ([]Session, error)           { return nil, nil }
func (s *stubStore) DeleteSession(context.Context, string) error               { return nil }
func (s *stubStore) AppendMessage(context.Context, Message) (int64, error)     { return 0, nil }
func (s *stubStore) RecentMessages(context.Context, string, int, int) ([]Message, error) {
	return nil, nil
}
func (s *stubStore) ListMessages(context.Context, string, int) ([]Message, error) {
	return nil, nil
}
func (s *stubStore) EpochMessages(context.Context, string, int) ([]Message, error) {
	return nil, nil
}
func (s *stubStore) CompactToNewEpoch(context.Context, string, string, int, []int64, string) (Session, error) {
	return Session{}, nil
}

func TestManagerIdleEvictsCacheEntries(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	store := &stubStore{}
	m := NewManager(context.Background(), store, Options{
		MaxQueue: 2,
		IdleTTL:  10 * time.Minute,
		Now:      nowFn,
		Logger:   slog.New(slog.DiscardHandler),
	})
	t.Cleanup(m.Close)

	key := Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	s, err := m.GetOrCreate(context.Background(), key)
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	if _, err := m.GetOrCreate(context.Background(), key); err != nil {
		t.Fatalf("GetOrCreate cached: %v", err)
	}
	if store.callCount() != 1 {
		t.Fatalf("store hits = %d, want 1 while cached", store.callCount())
	}

	advance(11 * time.Minute)
	got, err := m.GetByID(context.Background(), s.ID)
	if err != nil {
		t.Fatalf("GetByID after expiry: %v", err)
	}
	if got.ID != s.ID {
		t.Fatalf("GetByID = %+v", got)
	}
	if store.callCount() != 2 {
		t.Fatalf("store hits = %d, want 2 after idle expiry", store.callCount())
	}
	m.mu.Lock()
	if len(m.byKey) != 1 || len(m.byID) != 1 || len(m.touched) != 1 {
		t.Fatalf("cache sizes after reload: byKey=%d byID=%d touched=%d", len(m.byKey), len(m.byID), len(m.touched))
	}
	touched := m.touched[s.ID]
	m.mu.Unlock()
	if !touched.Equal(nowFn()) {
		t.Fatalf("touched = %v, want %v", touched, nowFn())
	}

	advance(11 * time.Minute)
	// A fresh lookup lazily evicts the stale entry and reloads from the store.
	if _, err := m.GetOrCreate(context.Background(), key); err != nil {
		t.Fatalf("GetOrCreate after idle expiry: %v", err)
	}
	if store.callCount() != 3 {
		t.Fatalf("store hits = %d, want 3 after second idle expiry", store.callCount())
	}
	m.mu.Lock()
	if len(m.byKey) != 1 || len(m.byID) != 1 || len(m.touched) != 1 {
		t.Fatalf("cache sizes after second reload: byKey=%d byID=%d touched=%d", len(m.byKey), len(m.byID), len(m.touched))
	}
	m.mu.Unlock()
}

func TestManagerIdleEvictsQueueWorker(t *testing.T) {
	store := &stubStore{}
	m := NewManager(context.Background(), store, Options{
		MaxQueue: 2,
		IdleTTL:  40 * time.Millisecond,
		Logger:   slog.New(slog.DiscardHandler),
	})
	t.Cleanup(m.Close)

	if err := m.SubmitWait(context.Background(), "s1", func(ctx context.Context) error { return nil }); err != nil {
		t.Fatalf("SubmitWait: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		_, exists := m.queues["s1"]
		m.mu.Unlock()
		if !exists {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle queue worker was not evicted")
		}
		time.Sleep(5 * time.Millisecond)
	}

	ran := make(chan struct{})
	if err := m.SubmitWait(context.Background(), "s1", func(ctx context.Context) error {
		close(ran)
		return nil
	}); err != nil {
		t.Fatalf("SubmitWait after eviction: %v", err)
	}
	<-ran
}

func waitForPending(t *testing.T, m *Manager, sessionID string, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		var pending int
		if q := m.queues[sessionID]; q != nil {
			pending = len(q.ch)
		}
		m.mu.Unlock()
		if pending >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending jobs = %d, want %d", pending, n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestManagerShutdownDrainsAcceptedJobs(t *testing.T) {
	m := NewManager(context.Background(), &stubStore{}, Options{
		MaxQueue: 4,
		IdleTTL:  -1,
		Logger:   slog.New(slog.DiscardHandler),
	})
	t.Cleanup(m.Close)

	started := make(chan struct{})
	release := make(chan struct{})
	if err := m.Submit("s1", func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatalf("Submit running: %v", err)
	}
	<-started

	pendingDone := make(chan error, 1)
	var pendingRan atomic.Bool
	go func() {
		pendingDone <- m.SubmitWait(context.Background(), "s1", func(ctx context.Context) error {
			pendingRan.Store(true)
			return nil
		})
	}()
	waitForPending(t, m, "s1", 1)

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownDone <- m.Shutdown(ctx)
	}()

	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Shutdown did not reject new jobs")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := m.Submit("s1", func(ctx context.Context) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Submit during Shutdown err = %v, want ErrClosed", err)
	}
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned before in-flight job finished: %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-pendingDone; err != nil {
		t.Fatalf("pending SubmitWait: %v", err)
	}
	if !pendingRan.Load() {
		t.Fatal("accepted pending job did not run before Shutdown returned")
	}
}

func TestManagerShutdownTimeoutCancelsJobs(t *testing.T) {
	m := NewManager(context.Background(), &stubStore{}, Options{
		MaxQueue: 4,
		IdleTTL:  -1,
		Logger:   slog.New(slog.DiscardHandler),
	})
	t.Cleanup(m.Close)

	started := make(chan struct{})
	jobErr := make(chan error, 1)
	if err := m.Submit("s1", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		err := ctx.Err()
		jobErr <- err
		return err
	}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := m.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown err = %v, want context.DeadlineExceeded", err)
	}
	if err := <-jobErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("job err = %v, want context.Canceled", err)
	}
	if err := m.Submit("s1", func(ctx context.Context) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Submit after Shutdown err = %v, want ErrClosed", err)
	}
}
