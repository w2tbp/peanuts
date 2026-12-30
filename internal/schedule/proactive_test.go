package schedule

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
)

type recordCall struct {
	ref         Ref
	at          time.Time
	opportunity string
	spoke       bool
}

type fakeStateStore struct {
	states  map[string]PeerState
	records []recordCall
	count   int
}

func newFakeStateStore() *fakeStateStore {
	return &fakeStateStore{states: make(map[string]PeerState)}
}

func (f *fakeStateStore) GetPeerState(ctx context.Context, ref Ref) (PeerState, error) {
	if st, ok := f.states[ref.SessionKey()]; ok {
		if st.Rhythm == "" {
			st.Rhythm = RhythmNormal
		}
		return st, nil
	}
	return PeerState{Ref: ref, Rhythm: RhythmNormal}, nil
}

func (f *fakeStateStore) MarkUserActive(ctx context.Context, ref Ref, at time.Time) error {
	st, _ := f.GetPeerState(ctx, ref)
	st.LastUserAt = at
	f.states[ref.SessionKey()] = st
	return nil
}

func (f *fakeStateStore) MarkBotActive(ctx context.Context, ref Ref, at time.Time, goodnight bool) error {
	st, _ := f.GetPeerState(ctx, ref)
	st.LastBotAt = at
	if goodnight {
		st.LastGoodnightAt = at
	}
	f.states[ref.SessionKey()] = st
	return nil
}

func (f *fakeStateStore) SetSilentUntil(ctx context.Context, ref Ref, until time.Time) error {
	st, _ := f.GetPeerState(ctx, ref)
	st.SilentUntil = until
	f.states[ref.SessionKey()] = st
	return nil
}

func (f *fakeStateStore) SetRhythm(ctx context.Context, ref Ref, rhythm string) error {
	st, _ := f.GetPeerState(ctx, ref)
	st.Rhythm = rhythm
	f.states[ref.SessionKey()] = st
	return nil
}

func (f *fakeStateStore) CountProactiveSince(ctx context.Context, ref Ref, since time.Time) (int, error) {
	return f.count, nil
}

func (f *fakeStateStore) RecordProactive(ctx context.Context, ref Ref, at time.Time, opportunity string, spoke bool) error {
	f.records = append(f.records, recordCall{ref: ref, at: at, opportunity: opportunity, spoke: spoke})
	st, _ := f.GetPeerState(ctx, ref)
	st.LastProactiveAt = at
	f.states[ref.SessionKey()] = st
	return nil
}

type fakeSpeaker struct {
	spoke      bool
	detail     string
	err        error
	calls      int
	lastTarget Ref
	lastOpp    Opportunity
}

func (f *fakeSpeaker) Gate(ctx context.Context, target Ref, opp Opportunity, state PeerState, job Job) (bool, string, error) {
	f.calls++
	f.lastTarget = target
	f.lastOpp = opp
	return f.spoke, f.detail, f.err
}

var groupRef = Ref{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}

func defaultSettings() ProactiveSettings {
	return ProactiveSettings{
		Enabled:    true,
		Threshold:  60,
		Cooldown:   180 * time.Minute,
		HourlyCap:  1,
		QuietStart: 1,
		QuietEnd:   8,
		Goodnight:  90 * time.Minute,
	}
}

func newTestProactive(store *fakeStateStore, speaker *fakeSpeaker, now time.Time, roll float64, settings ProactiveSettings) *Proactive {
	return NewProactive(ProactiveOptions{
		Store:    store,
		Speaker:  speaker,
		Settings: func() ProactiveSettings { return settings },
		Now:      func() time.Time { return now },
		Roll:     func() float64 { return roll },
	})
}

func proactiveSpec(occ string) JobSpec {
	return JobSpec{
		Trigger:  TriggerInterval,
		Every:    "1h",
		Target:   &Target{ChannelID: groupRef.ChannelID, Scope: groupRef.Scope, PeerID: groupRef.PeerID},
		Occasion: occ,
	}
}

func TestProactiveSkips(t *testing.T) {
	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.Local)
	cases := []struct {
		name     string
		now      time.Time
		settings func(*ProactiveSettings)
		spec     JobSpec
		state    *PeerState
		count    int
		want     string
	}{
		{name: "disabled", settings: func(s *ProactiveSettings) { s.Enabled = false }, want: "未开启"},
		{name: "invalid target", spec: JobSpec{Trigger: TriggerInterval, Every: "1h", Occasion: OccasionRandom}, want: "目标会话无效"},
		{name: "silent", state: &PeerState{SilentUntil: now.Add(30 * time.Minute)}, want: "群静音中"},
		{name: "group quiet rhythm", state: &PeerState{Rhythm: RhythmQuiet}, want: "群节奏为安静"},
		{name: "quiet hours", now: time.Date(2026, 12, 31, 2, 0, 0, 0, time.Local), want: "处于静默时段"},
		{name: "goodnight", state: &PeerState{LastGoodnightAt: now.Add(-30 * time.Minute)}, want: "刚说过晚安"},
		{name: "cooldown", state: &PeerState{LastProactiveAt: now.Add(-time.Hour)}, want: "冷却中"},
		{name: "hourly cap", count: 1, want: "已达每小时上限"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStateStore()
			speaker := &fakeSpeaker{spoke: true}
			settings := defaultSettings()
			if tc.settings != nil {
				tc.settings(&settings)
			}
			clock := tc.now
			if clock.IsZero() {
				clock = now
			}
			if tc.state != nil {
				tc.state.Ref = groupRef
				store.states[groupRef.SessionKey()] = *tc.state
			}
			store.count = tc.count
			p := newTestProactive(store, speaker, clock, 1.0, settings)
			spec := tc.spec
			if spec.Trigger == "" {
				spec = proactiveSpec(OccasionRandom)
			}
			out, err := p.Evaluate(context.Background(), Job{ID: "j1", Kind: KindProactive}, spec)
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if out.Decision != DecisionSkipped || !strings.Contains(out.Reason, tc.want) {
				t.Fatalf("outcome = %+v, want reason containing %q", out, tc.want)
			}
			if speaker.calls != 0 || len(store.records) != 0 {
				t.Fatalf("speaker/records should not run: calls=%d records=%d", speaker.calls, len(store.records))
			}
			if out.Spoke {
				t.Fatal("skipped outcome must not report spoke")
			}
			if !strings.Contains(out.Summary(), "跳过") {
				t.Fatalf("summary = %q", out.Summary())
			}
		})
	}
}

func TestProactiveC2CIgnoresGroupRhythm(t *testing.T) {
	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.Local)
	store := newFakeStateStore()
	ref := Ref{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	store.states[ref.SessionKey()] = PeerState{Ref: ref, Rhythm: RhythmQuiet}
	speaker := &fakeSpeaker{spoke: true}
	p := newTestProactive(store, speaker, now, 0.9, defaultSettings())
	spec := JobSpec{Trigger: TriggerInterval, Every: "1h", Target: &Target{ChannelID: ref.ChannelID, Scope: ref.Scope, PeerID: ref.PeerID}, Occasion: OccasionRandom}
	out, err := p.Evaluate(context.Background(), Job{ID: "j1", Kind: KindProactive}, spec)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if out.Decision != DecisionSpoke || speaker.calls != 1 {
		t.Fatalf("c2c outcome = %+v calls=%d", out, speaker.calls)
	}
	if len(store.records) != 1 || !store.records[0].spoke || store.records[0].opportunity != OccasionRandom {
		t.Fatalf("records = %+v", store.records)
	}
	if !store.records[0].at.Equal(now) {
		t.Fatalf("record at = %v", store.records[0].at)
	}
	if got := out.Summary(); got != "主动搭话：已发送（随性 72分）" {
		t.Fatalf("summary = %q", got)
	}
}

func TestProactiveThresholdAndGate(t *testing.T) {
	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.Local)
	ctx := context.Background()

	// Below threshold: no speaker call, no recorded attempt.
	store := newFakeStateStore()
	speaker := &fakeSpeaker{spoke: true}
	p := newTestProactive(store, speaker, now, 0.5, defaultSettings()) // 40 < 60
	out, err := p.Evaluate(ctx, Job{ID: "j1", Kind: KindProactive}, proactiveSpec(OccasionRandom))
	if err != nil {
		t.Fatalf("Evaluate below: %v", err)
	}
	if out.Decision != DecisionSilent || out.Opportunity.Score != 40 || !strings.Contains(out.Reason, "低于阈值 60") {
		t.Fatalf("below threshold outcome = %+v", out)
	}
	if speaker.calls != 0 || len(store.records) != 0 {
		t.Fatalf("below threshold called speaker/recorded: %d/%d", speaker.calls, len(store.records))
	}

	// Exactly at threshold → Gate called; model speaks.
	store = newFakeStateStore()
	speaker = &fakeSpeaker{spoke: true}
	p = newTestProactive(store, speaker, now, 0.75, defaultSettings()) // 60
	out, err = p.Evaluate(ctx, Job{ID: "j1", Kind: KindProactive}, proactiveSpec(OccasionRandom))
	if err != nil {
		t.Fatalf("Evaluate spoke: %v", err)
	}
	if out.Decision != DecisionSpoke || !out.Spoke || speaker.calls != 1 || speaker.lastTarget != groupRef {
		t.Fatalf("spoke outcome = %+v calls=%d target=%v", out, speaker.calls, speaker.lastTarget)
	}
	if speaker.lastOpp.Score != 60 || speaker.lastOpp.Kind != OccasionRandom {
		t.Fatalf("gate opportunity = %+v", speaker.lastOpp)
	}
	if len(store.records) != 1 || !store.records[0].spoke {
		t.Fatalf("records = %+v", store.records)
	}
	if got := out.Summary(); got != "主动搭话：已发送（随性 60分）" {
		t.Fatalf("summary = %q", got)
	}

	// Model chooses silence: attempt still recorded (cooldown applies).
	store = newFakeStateStore()
	speaker = &fakeSpeaker{spoke: false}
	p = newTestProactive(store, speaker, now, 0.9, defaultSettings())
	out, err = p.Evaluate(ctx, Job{ID: "j1", Kind: KindProactive}, proactiveSpec(OccasionRandom))
	if err != nil {
		t.Fatalf("Evaluate silent: %v", err)
	}
	if out.Decision != DecisionSilent || out.Spoke || out.Reason != "模型选择沉默" {
		t.Fatalf("silent outcome = %+v", out)
	}
	if len(store.records) != 1 || store.records[0].spoke {
		t.Fatalf("silent records = %+v", store.records)
	}
	if got := out.Summary(); got != "主动搭话：模型选择沉默（随性 72分）" {
		t.Fatalf("summary = %q", got)
	}

	// Gate error: attempt recorded and error propagated with outcome intact.
	store = newFakeStateStore()
	speaker = &fakeSpeaker{err: errors.New("llm down")}
	p = newTestProactive(store, speaker, now, 0.9, defaultSettings())
	out, err = p.Evaluate(ctx, Job{ID: "j1", Kind: KindProactive}, proactiveSpec(OccasionRandom))
	if err == nil || !strings.Contains(err.Error(), "llm down") {
		t.Fatalf("gate error = %v", err)
	}
	if out.Decision != DecisionSilent || len(store.records) != 1 || store.records[0].spoke {
		t.Fatalf("gate error outcome=%+v records=%+v", out, store.records)
	}
	store = newFakeStateStore()
	speaker = &fakeSpeaker{err: errors.New("llm down")}
	p = newTestProactive(store, speaker, now, 0.9, defaultSettings())
	summary, runErr := p.Run(ctx, Job{ID: "j1", Kind: KindProactive}, proactiveSpec(OccasionRandom))
	if runErr == nil || summary == "" {
		t.Fatalf("Run error: summary=%q err=%v", summary, runErr)
	}
}

func TestScoreOpportunity(t *testing.T) {
	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.Local)

	if o := ScoreOpportunity(JobSpec{Occasion: OccasionAppointment, Note: " 今晚八点开会 "}, PeerState{}, now, 0); o.Kind != OccasionAppointment || o.Score != 85 || o.Note != "今晚八点开会" || o.Label() != "约定" {
		t.Fatalf("appointment = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionAppointment}, PeerState{}, now, 0); o.Score != 0 {
		t.Fatalf("appointment without note = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionMiss}, PeerState{LastUserAt: now.Add(-3 * time.Hour)}, now, 0); o.Kind != OccasionMiss || o.Score != 64 || o.Label() != "想你" {
		t.Fatalf("miss 3h = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionMiss}, PeerState{LastBotAt: now.Add(-10 * time.Hour)}, now, 0); o.Score != 85 {
		t.Fatalf("miss 10h = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionMiss}, PeerState{LastUserAt: now.Add(-10 * time.Minute)}, now, 0); o.Score != 0 {
		t.Fatalf("miss 10m = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionMiss}, PeerState{}, now, 0); o.Score != 0 {
		t.Fatalf("miss no activity = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionRandom}, PeerState{}, now, 0); o.Score != 0 || o.Label() != "随性" {
		t.Fatalf("random 0 = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionRandom}, PeerState{}, now, 1); o.Score != 80 {
		t.Fatalf("random 1 = %+v", o)
	}
	if o := ScoreOpportunity(JobSpec{Occasion: OccasionRandom}, PeerState{}, now, 0.5); o.Score != 40 {
		t.Fatalf("random 0.5 = %+v", o)
	}

	// Empty occasion scores all classes and takes the max.
	state := PeerState{LastUserAt: now.Add(-3 * time.Hour)}
	if o := ScoreOpportunity(JobSpec{Note: "约定"}, state, now, 0.5); o.Kind != OccasionAppointment || o.Score != 85 {
		t.Fatalf("auto appointment = %+v", o)
	}
	fresh := PeerState{LastUserAt: now.Add(-10 * time.Minute)}
	if o := ScoreOpportunity(JobSpec{}, fresh, now, 0.5); o.Kind != OccasionRandom || o.Score != 40 {
		t.Fatalf("auto random = %+v", o)
	}
}

func TestInQuietWindow(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 31, h, 0, 0, 0, time.Local) }
	if inQuietWindow(at(3), 8, 8) {
		t.Fatal("start == end should disable quiet window")
	}
	for _, tc := range []struct {
		h    int
		want bool
	}{{0, false}, {1, true}, {7, true}, {8, false}, {14, false}} {
		if got := inQuietWindow(at(tc.h), 1, 8); got != tc.want {
			t.Errorf("1..8 at %d = %v, want %v", tc.h, got, tc.want)
		}
	}
	for _, tc := range []struct {
		h    int
		want bool
	}{{22, false}, {23, true}, {3, true}, {7, false}, {12, false}} {
		if got := inQuietWindow(at(tc.h), 23, 7); got != tc.want {
			t.Errorf("23..7 at %d = %v, want %v", tc.h, got, tc.want)
		}
	}
}

func TestRefSessionKeyRoundTrip(t *testing.T) {
	ref := Ref{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	if got := ref.SessionKey(); got != "qq-main:group:g1" {
		t.Fatalf("SessionKey = %q", got)
	}
	parsed, err := ParseSessionKey("qq-main:group:g1")
	if err != nil || parsed != ref {
		t.Fatalf("ParseSessionKey = %+v, %v", parsed, err)
	}
	for _, bad := range []string{"", "a:b", "a:group:", ":group:g", "a:channel:g"} {
		if _, err := ParseSessionKey(bad); err == nil {
			t.Errorf("ParseSessionKey(%q) should fail", bad)
		}
	}
}
