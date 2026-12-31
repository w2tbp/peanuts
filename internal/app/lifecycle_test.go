package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppCloseDrainsAcceptedSessionJobs(t *testing.T) {
	env := newTestEnv(t, nil)

	started := make(chan struct{})
	var finished atomic.Bool
	if err := env.app.sessions.Submit("s-drain", func(ctx context.Context) error {
		close(started)
		time.Sleep(120 * time.Millisecond)
		finished.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	<-started

	begin := time.Now()
	if err := env.app.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !finished.Load() {
		t.Fatal("Close returned before the accepted turn finished")
	}
	if elapsed := time.Since(begin); elapsed < 100*time.Millisecond {
		t.Fatalf("Close returned after %v, expected it to wait for the job", elapsed)
	}
}
