package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/schedule"
)

func TestJobsStore(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)

	spec := schedule.JobSpec{
		Trigger:  schedule.TriggerInterval,
		Every:    "1h",
		Target:   &schedule.Target{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"},
		Occasion: schedule.OccasionMiss,
		Note:     "测试",
	}
	created, err := db.CreateJob(ctx, schedule.Job{
		Kind:      schedule.KindProactive,
		Spec:      spec,
		Enabled:   true,
		NextRunAt: &next,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if created.ID == "" {
		t.Fatal("CreateJob should assign an ID")
	}

	got, err := db.GetJob(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.Kind != schedule.KindProactive || !got.Enabled || got.Spec.Occasion != schedule.OccasionMiss ||
		got.Spec.Every != "1h" || got.Spec.Target == nil || got.Spec.Target.PeerID != "g1" {
		t.Fatalf("round-trip job = %+v", got)
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(next) || got.LastRunAt != nil {
		t.Fatalf("times = next %v last %v", got.NextRunAt, got.LastRunAt)
	}
	if !got.CreatedAt.Equal(now) || !got.UpdatedAt.Equal(now) {
		t.Fatalf("created/updated = %v / %v", got.CreatedAt, got.UpdatedAt)
	}

	list, err := db.ListJobs(ctx)
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("ListJobs = %+v, %v", list, err)
	}

	// UpdateJobRun sets last run and clears next run.
	ranAt := now.Add(2 * time.Hour)
	if err := db.UpdateJobRun(ctx, created.ID, &ranAt, nil, false, ranAt); err != nil {
		t.Fatalf("UpdateJobRun: %v", err)
	}
	got, _ = db.GetJob(ctx, created.ID)
	if got.Enabled || got.NextRunAt != nil || got.LastRunAt == nil || !got.LastRunAt.Equal(ranAt) {
		t.Fatalf("after UpdateJobRun = %+v", got)
	}

	// UpdateJob replaces kind/spec/enabled/next but preserves last_run_at.
	spec2 := schedule.JobSpec{Trigger: schedule.TriggerCron, Cron: "0 4 * * *"}
	got.Kind = schedule.KindConsolidate
	got.Spec = spec2
	got.Enabled = true
	next2 := now.Add(24 * time.Hour)
	got.NextRunAt = &next2
	got.UpdatedAt = ranAt.Add(time.Minute)
	if err := db.UpdateJob(ctx, got); err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
	got2, _ := db.GetJob(ctx, created.ID)
	if got2.Kind != schedule.KindConsolidate || got2.Spec.Cron != "0 4 * * *" || !got2.Enabled ||
		got2.NextRunAt == nil || !got2.NextRunAt.Equal(next2) || got2.LastRunAt == nil || !got2.LastRunAt.Equal(ranAt) {
		t.Fatalf("after UpdateJob = %+v", got2)
	}

	if err := db.DeleteJob(ctx, created.ID); err != nil {
		t.Fatalf("DeleteJob: %v", err)
	}
	if _, err := db.GetJob(ctx, created.ID); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("GetJob after delete err = %v", err)
	}
	if err := db.UpdateJob(ctx, got); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("UpdateJob missing err = %v", err)
	}
	if err := db.UpdateJobRun(ctx, created.ID, nil, nil, false, now); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("UpdateJobRun missing err = %v", err)
	}
	if err := db.DeleteJob(ctx, created.ID); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("DeleteJob missing err = %v", err)
	}
}

func TestPeerStateStore(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	ref := schedule.Ref{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	// Missing state yields normal rhythm and zero times.
	st, err := db.GetPeerState(ctx, ref)
	if err != nil {
		t.Fatalf("GetPeerState missing: %v", err)
	}
	if st.Rhythm != schedule.RhythmNormal || !st.LastUserAt.IsZero() || !st.SilentUntil.IsZero() {
		t.Fatalf("default state = %+v", st)
	}

	// MarkUserActive is monotonic.
	if err := db.MarkUserActive(ctx, ref, base); err != nil {
		t.Fatalf("MarkUserActive: %v", err)
	}
	if err := db.MarkUserActive(ctx, ref, base.Add(-time.Hour)); err != nil {
		t.Fatalf("MarkUserActive older: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.LastUserAt.Equal(base) {
		t.Fatalf("LastUserAt = %v, want %v", st.LastUserAt, base)
	}

	// MarkBotActive with and without goodnight.
	if err := db.MarkBotActive(ctx, ref, base.Add(time.Minute), false); err != nil {
		t.Fatalf("MarkBotActive: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.LastBotAt.Equal(base.Add(time.Minute)) || !st.LastGoodnightAt.IsZero() {
		t.Fatalf("after bot active = %+v", st)
	}
	if err := db.MarkBotActive(ctx, ref, base.Add(2*time.Minute), true); err != nil {
		t.Fatalf("MarkBotActive goodnight: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.LastGoodnightAt.Equal(base.Add(2 * time.Minute)) {
		t.Fatalf("LastGoodnightAt = %v", st.LastGoodnightAt)
	}

	// Silent until set, extended, then cleared.
	until := base.Add(30 * time.Minute)
	if err := db.SetSilentUntil(ctx, ref, until); err != nil {
		t.Fatalf("SetSilentUntil: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.SilentUntil.Equal(until) {
		t.Fatalf("SilentUntil = %v", st.SilentUntil)
	}
	if err := db.SetSilentUntil(ctx, ref, time.Time{}); err != nil {
		t.Fatalf("clear silent: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.SilentUntil.IsZero() {
		t.Fatalf("SilentUntil after clear = %v", st.SilentUntil)
	}
	// Existing fields preserved after silent/rhythm writes.
	if !st.LastUserAt.Equal(base) || !st.LastGoodnightAt.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("state lost fields: %+v", st)
	}

	// Rhythm validation and persistence.
	if err := db.SetRhythm(ctx, ref, "bogus"); err == nil {
		t.Fatal("SetRhythm bogus should fail")
	}
	if err := db.SetRhythm(ctx, ref, schedule.RhythmQuiet); err != nil {
		t.Fatalf("SetRhythm: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if st.Rhythm != schedule.RhythmQuiet {
		t.Fatalf("Rhythm = %q", st.Rhythm)
	}

	// Proactive log + monotonic last_proactive_at.
	if err := db.RecordProactive(ctx, ref, base.Add(3*time.Hour), schedule.OccasionMiss, false); err != nil {
		t.Fatalf("RecordProactive silent: %v", err)
	}
	if err := db.RecordProactive(ctx, ref, base.Add(4*time.Hour), schedule.OccasionRandom, true); err != nil {
		t.Fatalf("RecordProactive spoke: %v", err)
	}
	if err := db.RecordProactive(ctx, ref, base.Add(2*time.Hour), schedule.OccasionRandom, true); err != nil {
		t.Fatalf("RecordProactive older: %v", err)
	}
	st, _ = db.GetPeerState(ctx, ref)
	if !st.LastProactiveAt.Equal(base.Add(4 * time.Hour)) {
		t.Fatalf("LastProactiveAt = %v", st.LastProactiveAt)
	}
	// Count only spoke=1 attempts since the cutoff.
	n, err := db.CountProactiveSince(ctx, ref, base.Add(time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("CountProactiveSince = %d, %v", n, err)
	}
	n, err = db.CountProactiveSince(ctx, ref, base.Add(3*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("CountProactiveSince cutoff = %d, %v", n, err)
	}
	// Other peers are isolated.
	other := schedule.Ref{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g2"}
	n, err = db.CountProactiveSince(ctx, other, base)
	if err != nil || n != 0 {
		t.Fatalf("other peer count = %d, %v", n, err)
	}
	ost, err := db.GetPeerState(ctx, other)
	if err != nil || ost.Rhythm != schedule.RhythmNormal || !ost.LastProactiveAt.IsZero() {
		t.Fatalf("other peer state = %+v, %v", ost, err)
	}
}
