package session_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
	"peanuts/internal/storage"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func openDB(t *testing.T) *storage.DB {
	t.Helper()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newManager(t *testing.T, db *storage.DB, maxQueue int) *session.Manager {
	t.Helper()
	m := session.NewManager(context.Background(), db, session.Options{
		MaxQueue: maxQueue,
		Logger:   discardLogger(),
	})
	t.Cleanup(m.Close)
	return m
}

func TestKeyParseRoundTrip(t *testing.T) {
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "group-1"}
	got, err := session.ParseKey(key.String())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got != key {
		t.Fatalf("roundtrip = %+v, want %+v", got, key)
	}
	for _, bad := range []string{"", "a:b", "a::c", ":b:c", "a:b:"} {
		if _, err := session.ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) should fail", bad)
		}
	}
}

func TestManagerSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	m := newManager(t, db, 4)
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "group-1"}

	s1, err := m.GetOrCreate(ctx, key)
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	if s1.ID == "" || s1.ChannelID != "qq-main" || s1.Scope != channel.ScopeGroup || s1.PeerID != "group-1" {
		t.Fatalf("unexpected session: %+v", s1)
	}
	if s1.Epoch != 0 {
		t.Fatalf("fresh epoch = %d, want 0", s1.Epoch)
	}
	s2, err := m.GetOrCreate(ctx, key)
	if err != nil || s2.ID != s1.ID {
		t.Fatalf("GetOrCreate not idempotent: %+v, %v", s2, err)
	}
	if got, err := m.Get(ctx, key); err != nil || got.ID != s1.ID {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if got, err := m.GetByID(ctx, s1.ID); err != nil || got.ID != s1.ID {
		t.Fatalf("GetByID = %+v, %v", got, err)
	}

	missingKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "nobody"}
	if _, err := m.Get(ctx, missingKey); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("Get missing err = %v, want ErrNotFound", err)
	}
	if _, err := m.GetByID(ctx, "no-such-id"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("GetByID missing err = %v, want ErrNotFound", err)
	}
	if _, err := m.GetOrCreate(ctx, session.Key{}); err == nil {
		t.Fatal("GetOrCreate with empty key should fail")
	}

	sm, err := m.SetModel(ctx, key, "deepseek-reasoner")
	if err != nil || sm.Model != "deepseek-reasoner" {
		t.Fatalf("SetModel = %+v, %v", sm, err)
	}
	if got, _ := m.Get(ctx, key); got.Model != "deepseek-reasoner" {
		t.Fatalf("cached model = %q", got.Model)
	}
	sp, err := m.SetPreset(ctx, key, "catgirl")
	if err != nil || sp.Preset != "catgirl" {
		t.Fatalf("SetPreset = %+v, %v", sp, err)
	}

	re, err := m.ResetEpoch(ctx, key)
	if err != nil || re.Epoch != 1 {
		t.Fatalf("ResetEpoch = %+v, %v", re, err)
	}

	// Transcript is filtered by epoch: /new must not leak pre-reset messages.
	if _, err := db.AppendMessage(ctx, session.Message{
		ChannelID: "qq-main", SessionID: s1.ID, Epoch: 0, Role: "user", Content: "old", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("append old: %v", err)
	}
	if _, err := db.AppendMessage(ctx, session.Message{
		ChannelID: "qq-main", SessionID: s1.ID, Epoch: 1, Role: "user", Content: "new", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("append new: %v", err)
	}
	msgs, err := db.RecentMessages(ctx, s1.ID, 1, 10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "new" {
		t.Fatalf("epoch filter = %+v", msgs)
	}

	// Simulate a restart: a fresh manager over the same store sees the same session.
	m.Close()
	m2 := newManager(t, db, 4)
	got, err := m2.GetOrCreate(ctx, key)
	if err != nil {
		t.Fatalf("GetOrCreate after restart: %v", err)
	}
	if got.ID != s1.ID || got.Epoch != 1 || got.Model != "deepseek-reasoner" || got.Preset != "catgirl" {
		t.Fatalf("restart session = %+v", got)
	}
	list, err := m2.List(ctx)
	if err != nil || len(list) != 1 || list[0].ID != s1.ID {
		t.Fatalf("List = %+v, %v", list, err)
	}

	if err := m2.Delete(ctx, s1.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := m2.Get(ctx, key); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("Get after delete err = %v, want ErrNotFound", err)
	}
	if _, err := m2.GetByID(ctx, s1.ID); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("GetByID after delete err = %v, want ErrNotFound", err)
	}
	fresh, err := m2.GetOrCreate(ctx, key)
	if err != nil || fresh.ID == s1.ID || fresh.Epoch != 0 {
		t.Fatalf("recreate after delete = %+v, %v", fresh, err)
	}
}

func TestManagerSetEpoch(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	m := newManager(t, db, 4)
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "user-1"}
	s, err := m.GetOrCreate(ctx, key)
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	m.SetEpoch("no-such-id", 9)
	m.SetEpoch(s.ID, 5)
	if got, err := m.Get(ctx, key); err != nil || got.Epoch != 5 {
		t.Fatalf("Get after SetEpoch = %+v, %v", got, err)
	}
	if got, err := m.GetByID(ctx, s.ID); err != nil || got.Epoch != 5 {
		t.Fatalf("GetByID after SetEpoch = %+v, %v", got, err)
	}
	if got, err := m.GetOrCreate(ctx, key); err != nil || got.Epoch != 5 {
		t.Fatalf("GetOrCreate after SetEpoch = %+v, %v", got, err)
	}
}

func TestManagerQueueSerialAndParallel(t *testing.T) {
	ctx := context.Background()
	m := newManager(t, openDB(t), 8)

	var mu sync.Mutex
	var order []string
	started := make(chan struct{})
	gate := make(chan struct{})
	firstDone := make(chan struct{})

	if err := m.Submit("s-serial", func(ctx context.Context) error {
		mu.Lock()
		order = append(order, "start1")
		mu.Unlock()
		close(started)
		<-gate
		mu.Lock()
		order = append(order, "end1")
		mu.Unlock()
		close(firstDone)
		return nil
	}); err != nil {
		t.Fatalf("Submit first: %v", err)
	}
	<-started

	second := make(chan error, 1)
	go func() {
		second <- m.SubmitWait(ctx, "s-serial", func(ctx context.Context) error {
			mu.Lock()
			order = append(order, "job2")
			mu.Unlock()
			return nil
		})
	}()
	select {
	case <-second:
		t.Fatal("second job ran before first finished")
	case <-time.After(60 * time.Millisecond):
	}
	close(gate)
	if err := <-second; err != nil {
		t.Fatalf("second job: %v", err)
	}
	<-firstDone
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	want := []string{"start1", "end1", "job2"}
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}

	// Different sessions must not block each other.
	blockStarted := make(chan struct{})
	blockGate := make(chan struct{})
	blockDone := make(chan error, 1)
	go func() {
		blockDone <- m.SubmitWait(ctx, "s-blocked", func(ctx context.Context) error {
			close(blockStarted)
			<-blockGate
			return nil
		})
	}()
	<-blockStarted
	fastCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := m.SubmitWait(fastCtx, "s-other", func(ctx context.Context) error { return nil }); err != nil {
		t.Fatalf("other session job blocked: %v", err)
	}
	close(blockGate)
	if err := <-blockDone; err != nil {
		t.Fatalf("blocked job: %v", err)
	}
}

func TestManagerQueueFullAndStatus(t *testing.T) {
	m := newManager(t, openDB(t), 2)

	started := make(chan struct{})
	release := make(chan struct{})
	if err := m.Submit("s1", func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatalf("Submit running job: %v", err)
	}
	<-started

	var ran atomic.Int32
	for i := 0; i < 2; i++ {
		if err := m.Submit("s1", func(ctx context.Context) error {
			ran.Add(1)
			return nil
		}); err != nil {
			t.Fatalf("Submit pending %d: %v", i, err)
		}
	}
	if err := m.Submit("s1", func(ctx context.Context) error { return nil }); !errors.Is(err, session.ErrQueueFull) {
		t.Fatalf("overflow err = %v, want ErrQueueFull", err)
	}
	st := m.QueueStatus("s1")
	if st.Pending != 2 || st.Running != 1 || !st.Busy() {
		t.Fatalf("status = %+v, want Pending=2 Running=1", st)
	}
	if st := m.QueueStatus("unknown"); st.Busy() {
		t.Fatalf("unknown status = %+v", st)
	}

	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !m.QueueStatus("s1").Busy() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := m.QueueStatus("s1"); st.Busy() {
		t.Fatalf("queue still busy after drain: %+v", st)
	}
	if ran.Load() != 2 {
		t.Fatalf("pending jobs ran = %d, want 2", ran.Load())
	}
}

func TestManagerCloseCancelsAndRejects(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	m := session.NewManager(ctx, db, session.Options{MaxQueue: 4, Logger: discardLogger()})

	runningErr := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		runningErr <- m.SubmitWait(ctx, "s1", func(jobCtx context.Context) error {
			close(started)
			<-jobCtx.Done()
			return jobCtx.Err()
		})
	}()
	<-started

	pendingErr := make(chan error, 1)
	go func() {
		pendingErr <- m.SubmitWait(ctx, "s1", func(jobCtx context.Context) error { return nil })
	}()
	// Give SubmitWait a moment to enqueue before closing.
	time.Sleep(30 * time.Millisecond)

	m.Close()
	if err := <-runningErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("running job err = %v, want context.Canceled", err)
	}
	if err := <-pendingErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("pending job err = %v, want context.Canceled", err)
	}
	if err := m.Submit("s1", func(ctx context.Context) error { return nil }); !errors.Is(err, session.ErrClosed) {
		t.Fatalf("Submit after close err = %v, want ErrClosed", err)
	}
	if err := m.SubmitWait(ctx, "s1", func(ctx context.Context) error { return nil }); !errors.Is(err, session.ErrClosed) {
		t.Fatalf("SubmitWait after close err = %v, want ErrClosed", err)
	}
	m.Close() // idempotent
}

func TestManagerConcurrentGetOrCreate(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	m := newManager(t, db, 4)
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "user-1"}

	const n = 12
	ids := make(chan string, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := m.GetOrCreate(ctx, key)
			if err != nil {
				errs <- err
				return
			}
			ids <- s.ID
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatalf("GetOrCreate: %v", err)
	}
	var first string
	for id := range ids {
		if first == "" {
			first = id
		} else if id != first {
			t.Fatalf("concurrent GetOrCreate returned different ids: %q vs %q", first, id)
		}
	}
	list, err := db.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("sessions in db = %d, want 1", len(list))
	}
}

func TestManagerMaxQueueFnAppliesToNewQueues(t *testing.T) {
	db := openDB(t)
	var live atomic.Int32
	live.Store(1)
	m := session.NewManager(context.Background(), db, session.Options{
		MaxQueue:   4,
		MaxQueueFn: func() int { return int(live.Load()) },
		Logger:     discardLogger(),
	})
	t.Cleanup(m.Close)

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	block := func(ctx context.Context) error {
		started <- struct{}{}
		<-release
		return nil
	}
	fill := func(sessionID string, pending int) {
		t.Helper()
		if err := m.Submit(sessionID, block); err != nil {
			t.Fatalf("Submit running: %v", err)
		}
		<-started
		for i := 0; i < pending; i++ {
			if err := m.Submit(sessionID, func(ctx context.Context) error { return nil }); err != nil {
				t.Fatalf("Submit pending %d: %v", i, err)
			}
		}
		if err := m.Submit(sessionID, func(ctx context.Context) error { return nil }); !errors.Is(err, session.ErrQueueFull) {
			t.Fatalf("overflow err = %v, want ErrQueueFull", err)
		}
	}
	fill("s-live-1", 1)
	live.Store(3)
	fill("s-live-2", 3)
	close(release)
}
