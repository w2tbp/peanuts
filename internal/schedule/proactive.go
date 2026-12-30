package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"time"

	"peanuts/internal/channel"
)

const (
	DecisionSpoke   = "spoke"
	DecisionSilent  = "silent"
	DecisionSkipped = "skipped"
)

// ProactiveSettings are the knobs read from config on every evaluation, so
// admin changes take effect without restarting the scheduler.
type ProactiveSettings struct {
	Enabled    bool
	Threshold  int
	Cooldown   time.Duration
	HourlyCap  int
	QuietStart int
	QuietEnd   int
	Goodnight  time.Duration
}

// Opportunity is one scored reason to speak proactively.
type Opportunity struct {
	Kind   string
	Score  int
	Reason string
	Note   string
}

func (o Opportunity) Label() string {
	switch o.Kind {
	case OccasionAppointment:
		return "约定"
	case OccasionMiss:
		return "想你"
	case OccasionRandom:
		return "随性"
	}
	return "随性"
}

// ProactiveOutcome describes what Evaluate decided.
type ProactiveOutcome struct {
	Decision    string
	Reason      string
	Opportunity Opportunity
	Spoke       bool
}

// Summary renders a short Chinese line for job run results and logs.
func (o ProactiveOutcome) Summary() string {
	switch o.Decision {
	case DecisionSpoke:
		reason := o.Reason
		if reason == "" {
			reason = "已发送"
		}
		return fmt.Sprintf("主动搭话：%s（%s %d分）", reason, o.Opportunity.Label(), o.Opportunity.Score)
	case DecisionSilent:
		reason := o.Reason
		if reason == "" {
			reason = "模型选择沉默"
		}
		return fmt.Sprintf("主动搭话：%s（%s %d分）", reason, o.Opportunity.Label(), o.Opportunity.Score)
	default:
		reason := o.Reason
		if reason == "" {
			reason = "未满足条件"
		}
		return fmt.Sprintf("主动搭话：跳过（%s）", reason)
	}
}

// Speaker asks the model whether to speak and delivers via qq_send.
type Speaker interface {
	Gate(ctx context.Context, target Ref, opp Opportunity, state PeerState, job Job) (spoke bool, detail string, err error)
}

// ProactiveOptions wires a Proactive service.
type ProactiveOptions struct {
	Store    StateStore
	Speaker  Speaker
	Settings func() ProactiveSettings
	Now      func() time.Time
	Roll     func() float64
	Logger   *slog.Logger
}

// Proactive evaluates opportunities and applies anti-disturb rules.
type Proactive struct {
	store    StateStore
	speaker  Speaker
	settings func() ProactiveSettings
	now      func() time.Time
	roll     func() float64
	log      *slog.Logger
}

func NewProactive(opts ProactiveOptions) *Proactive {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	roll := opts.Roll
	if roll == nil {
		roll = rand.Float64
	}
	settings := opts.Settings
	if settings == nil {
		settings = func() ProactiveSettings { return ProactiveSettings{} }
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Proactive{
		store:    opts.Store,
		speaker:  opts.Speaker,
		settings: settings,
		now:      now,
		roll:     roll,
		log:      log,
	}
}

// Run is the schedule.Runner for proactive jobs.
func (p *Proactive) Run(ctx context.Context, job Job, spec JobSpec) (string, error) {
	outcome, err := p.Evaluate(ctx, job, spec)
	if err != nil {
		if outcome.Decision == "" {
			return "", err
		}
		return outcome.Summary(), err
	}
	return outcome.Summary(), nil
}

func skipped(reason string) ProactiveOutcome {
	return ProactiveOutcome{Decision: DecisionSkipped, Reason: reason}
}

// Evaluate applies hard constraints, scores the opportunity and, when above
// threshold, asks the Speaker whether to speak.
func (p *Proactive) Evaluate(ctx context.Context, job Job, spec JobSpec) (ProactiveOutcome, error) {
	settings := p.settings()
	now := p.now()
	ref := spec.Target.Ref()

	if !settings.Enabled {
		return skipped("主动搭话未开启"), nil
	}
	if !ref.Valid() {
		return skipped("目标会话无效"), nil
	}
	state, err := p.store.GetPeerState(ctx, ref)
	if err != nil {
		return ProactiveOutcome{}, err
	}
	if ref.Scope == channel.ScopeGroup && IsSilent(state, now) {
		return skipped("群静音中"), nil
	}
	if ref.Scope == channel.ScopeGroup && state.Rhythm == RhythmQuiet {
		return skipped("群节奏为安静"), nil
	}
	if inQuietWindow(now, settings.QuietStart, settings.QuietEnd) {
		return skipped("处于静默时段"), nil
	}
	if settings.Goodnight > 0 && !state.LastGoodnightAt.IsZero() && now.Sub(state.LastGoodnightAt) < settings.Goodnight {
		return skipped("刚说过晚安"), nil
	}
	if settings.Cooldown > 0 && !state.LastProactiveAt.IsZero() && now.Sub(state.LastProactiveAt) < settings.Cooldown {
		return skipped("冷却中"), nil
	}
	if settings.HourlyCap > 0 {
		n, err := p.store.CountProactiveSince(ctx, ref, now.Add(-time.Hour))
		if err != nil {
			return ProactiveOutcome{}, err
		}
		if n >= settings.HourlyCap {
			return skipped("已达每小时上限"), nil
		}
	}

	opp := ScoreOpportunity(spec, state, now, p.roll())
	if opp.Score < settings.Threshold {
		return ProactiveOutcome{
			Decision:    DecisionSilent,
			Reason:      fmt.Sprintf("低于阈值 %d", settings.Threshold),
			Opportunity: opp,
		}, nil
	}
	if p.speaker == nil {
		return ProactiveOutcome{Decision: DecisionSilent, Reason: "未配置执行器", Opportunity: opp},
			fmt.Errorf("schedule: proactive speaker not configured")
	}

	spoke, detail, gateErr := p.speaker.Gate(ctx, ref, opp, state, job)
	if detail == "" {
		if spoke {
			detail = "已发送"
		} else {
			detail = "模型选择沉默"
		}
	}
	recErr := p.store.RecordProactive(ctx, ref, now, opp.Kind, spoke)
	decision := DecisionSilent
	if spoke {
		decision = DecisionSpoke
	}
	outcome := ProactiveOutcome{Decision: decision, Reason: detail, Opportunity: opp, Spoke: spoke}
	if gateErr != nil {
		return outcome, gateErr
	}
	if recErr != nil {
		p.log.Warn("schedule: record proactive attempt failed", "peer", ref.SessionKey(), "err", recErr)
		return outcome, recErr
	}
	return outcome, nil
}

// ScoreOpportunity scores 约定 / 想你 / 随性. An empty spec.Occasion scores
// all three classes and returns the best one.
func ScoreOpportunity(spec JobSpec, state PeerState, now time.Time, roll float64) Opportunity {
	switch spec.Occasion {
	case OccasionAppointment:
		return scoreAppointment(spec.Note)
	case OccasionMiss:
		return scoreMiss(state, now)
	case OccasionRandom:
		return scoreRandom(roll)
	default:
		cands := []Opportunity{
			scoreAppointment(spec.Note),
			scoreMiss(state, now),
			scoreRandom(roll),
		}
		best := cands[0]
		for _, c := range cands[1:] {
			if c.Score > best.Score {
				best = c
			}
		}
		return best
	}
}

func scoreAppointment(note string) Opportunity {
	note = strings.TrimSpace(note)
	if note == "" {
		return Opportunity{Kind: OccasionAppointment, Score: 0, Reason: "约定缺少说明"}
	}
	return Opportunity{Kind: OccasionAppointment, Score: 85, Note: note, Reason: "约定：" + note}
}

func scoreMiss(state PeerState, now time.Time) Opportunity {
	last := latestTime(state.LastUserAt, state.LastBotAt, state.LastProactiveAt)
	if last.IsZero() {
		return Opportunity{Kind: OccasionMiss, Score: 0, Reason: "暂无活跃记录"}
	}
	idle := now.Sub(last)
	if idle < 30*time.Minute {
		return Opportunity{Kind: OccasionMiss, Score: 0, Reason: "刚刚活跃过"}
	}
	hours := int(idle / time.Hour)
	score := 40 + hours*8
	if score > 85 {
		score = 85
	}
	return Opportunity{
		Kind:   OccasionMiss,
		Score:  score,
		Reason: fmt.Sprintf("已安静 %d 分钟", int(idle/time.Minute)),
	}
}

func scoreRandom(roll float64) Opportunity {
	if roll < 0 {
		roll = 0
	}
	if roll > 1 {
		roll = 1
	}
	return Opportunity{Kind: OccasionRandom, Score: int(roll * 80), Reason: "随性冒出"}
}

func latestTime(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// inQuietWindow checks [start, end) hour window; start == end disables it and
// windows that wrap midnight (e.g. 23 → 7) are supported.
func inQuietWindow(now time.Time, start, end int) bool {
	if start < 0 || start > 23 || end < 0 || end > 23 || start == end {
		return false
	}
	h := now.Hour()
	if start < end {
		return h >= start && h < end
	}
	return h >= start || h < end
}
