package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/cron"
)

const (
	KindProactive   = "proactive"
	KindConsolidate = "consolidate"
	KindCleanup     = "cleanup"
	KindDigest      = "digest"
)

const (
	TriggerCron     = "cron"
	TriggerInterval = "interval"
	TriggerOnce     = "once"
)

const (
	OccasionAppointment = "appointment"
	OccasionMiss        = "miss"
	OccasionRandom      = "random"
)

const (
	RhythmQuiet  = "quiet"
	RhythmNormal = "normal"
	RhythmChatty = "chatty"
)

var (
	ErrNotFound = errors.New("schedule: job not found")
	ErrBusy     = errors.New("schedule: job already running")
)

// InvalidError marks validation failures so callers can map them to 400.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return "schedule: " + e.Msg }

func invalidf(format string, args ...any) error {
	return &InvalidError{Msg: fmt.Sprintf(format, args...)}
}

// IsInvalid reports whether err is a job validation error.
func IsInvalid(err error) bool {
	var ie *InvalidError
	return errors.As(err, &ie)
}

// ValidRhythm reports whether rhythm is one of the accepted group rhythm gears.
func ValidRhythm(rhythm string) bool {
	return rhythm == RhythmQuiet || rhythm == RhythmNormal || rhythm == RhythmChatty
}

// ValidKind reports whether kind is a registered job kind.
func ValidKind(kind string) bool {
	switch kind {
	case KindProactive, KindConsolidate, KindCleanup, KindDigest:
		return true
	}
	return false
}

// Ref identifies a conversation peer, matching session.Key semantics.
type Ref struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
}

func (r Ref) Valid() bool {
	return r.ChannelID != "" && r.PeerID != "" && (r.Scope == channel.ScopeC2C || r.Scope == channel.ScopeGroup)
}

func (r Ref) SessionKey() string {
	return r.ChannelID + ":" + string(r.Scope) + ":" + r.PeerID
}

// ParseSessionKey parses the "channel:scope:peer" session key format.
func ParseSessionKey(s string) (Ref, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return Ref{}, fmt.Errorf("schedule: invalid session key %q", s)
	}
	ref := Ref{ChannelID: parts[0], Scope: channel.Scope(parts[1]), PeerID: parts[2]}
	if !ref.Valid() {
		return Ref{}, fmt.Errorf("schedule: invalid session key %q", s)
	}
	return ref, nil
}

// Target is the destination of a proactive or digest job.
type Target struct {
	ChannelID string        `json:"channel_id"`
	Scope     channel.Scope `json:"scope"`
	PeerID    string        `json:"peer_id"`
}

func (t *Target) Ref() Ref {
	if t == nil {
		return Ref{}
	}
	return Ref{ChannelID: t.ChannelID, Scope: t.Scope, PeerID: t.PeerID}
}

// PeerState is the per-peer runtime state used by proactive awakening and
// group controls (/silent, /quiet /normal /chatty).
type PeerState struct {
	Ref             Ref
	LastUserAt      time.Time
	LastBotAt       time.Time
	LastGoodnightAt time.Time
	LastProactiveAt time.Time
	SilentUntil     time.Time
	Rhythm          string
	UpdatedAt       time.Time
}

// StateStore persists PeerState and proactive attempt logs.
// The implementation lives in internal/storage.
type StateStore interface {
	GetPeerState(ctx context.Context, ref Ref) (PeerState, error)
	MarkUserActive(ctx context.Context, ref Ref, at time.Time) error
	MarkBotActive(ctx context.Context, ref Ref, at time.Time, goodnight bool) error
	SetSilentUntil(ctx context.Context, ref Ref, until time.Time) error
	SetRhythm(ctx context.Context, ref Ref, rhythm string) error
	CountProactiveSince(ctx context.Context, ref Ref, since time.Time) (int, error)
	RecordProactive(ctx context.Context, ref Ref, at time.Time, opportunity string, spoke bool) error
}

// IsSilent reports whether the peer is currently muted via /silent.
func IsSilent(state PeerState, now time.Time) bool {
	return !state.SilentUntil.IsZero() && state.SilentUntil.After(now)
}

// JobSpec describes when and how a job fires. JSON shape is persisted in
// jobs.spec_json.
type JobSpec struct {
	Trigger  string  `json:"trigger"`
	Cron     string  `json:"cron,omitempty"`
	Every    string  `json:"every,omitempty"`
	At       string  `json:"at,omitempty"`
	Target   *Target `json:"target,omitempty"`
	Occasion string  `json:"occasion,omitempty"`
	Note     string  `json:"note,omitempty"`
}

// Validate checks the spec shape for kind. Time-in-the-future checks for
// once jobs happen in Scheduler.Create/Update where the clock is known.
func (s JobSpec) Validate(kind string) error {
	if !ValidKind(kind) {
		return invalidf("unknown job kind %q", kind)
	}
	switch s.Trigger {
	case TriggerCron:
		if strings.TrimSpace(s.Cron) == "" {
			return invalidf("cron trigger requires cron expression")
		}
		if _, err := cron.Parse(s.Cron); err != nil {
			return invalidf("invalid cron expression: %v", err)
		}
	case TriggerInterval:
		d, err := time.ParseDuration(strings.TrimSpace(s.Every))
		if err != nil || d < time.Second {
			return invalidf("interval trigger requires every >= 1s")
		}
	case TriggerOnce:
		if _, err := time.Parse(time.RFC3339, strings.TrimSpace(s.At)); err != nil {
			return invalidf("once trigger requires RFC3339 time: %v", err)
		}
	default:
		return invalidf("unknown trigger %q", s.Trigger)
	}
	switch kind {
	case KindProactive:
		if !s.Target.Ref().Valid() {
			return invalidf("proactive job requires a valid target")
		}
		switch s.Occasion {
		case "", OccasionAppointment, OccasionMiss, OccasionRandom:
		default:
			return invalidf("unknown occasion %q", s.Occasion)
		}
	case KindDigest:
		if !s.Target.Ref().Valid() {
			return invalidf("digest job requires a valid target")
		}
	}
	return nil
}

// Next returns the next fire time strictly after the given moment. A nil
// result means the job has no further occurrences (one-shot in the past).
func (s JobSpec) Next(after time.Time) (*time.Time, error) {
	switch s.Trigger {
	case TriggerCron:
		sched, err := cron.Parse(s.Cron)
		if err != nil {
			return nil, invalidf("invalid cron expression: %v", err)
		}
		next := sched.Next(after)
		if next.IsZero() {
			return nil, nil
		}
		return &next, nil
	case TriggerInterval:
		d, err := time.ParseDuration(strings.TrimSpace(s.Every))
		if err != nil || d < time.Second {
			return nil, invalidf("interval trigger requires every >= 1s")
		}
		next := after.Add(d)
		return &next, nil
	case TriggerOnce:
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(s.At))
		if err != nil {
			return nil, invalidf("once trigger requires RFC3339 time: %v", err)
		}
		if at.After(after) {
			return &at, nil
		}
		return nil, nil
	default:
		return nil, invalidf("unknown trigger %q", s.Trigger)
	}
}

// Job is a persisted schedule entry.
type Job struct {
	ID        string
	Kind      string
	Spec      JobSpec
	Enabled   bool
	LastRunAt *time.Time
	NextRunAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Store persists jobs. The implementation lives in internal/storage.
type Store interface {
	ListJobs(ctx context.Context) ([]Job, error)
	GetJob(ctx context.Context, id string) (Job, error)
	CreateJob(ctx context.Context, j Job) (Job, error)
	UpdateJob(ctx context.Context, j Job) error
	DeleteJob(ctx context.Context, id string) error
	UpdateJobRun(ctx context.Context, id string, lastRunAt, nextRunAt *time.Time, enabled bool, updatedAt time.Time) error
}
