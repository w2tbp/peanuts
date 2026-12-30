package memory

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"peanuts/internal/cron"
)

// Consolidate builds one day's diary entries and relation edges for every peer
// with activity on that day. Passing an empty day consolidates yesterday in
// the service clock's location. It is deterministic and idempotent: re-running
// a day rewrites that day's diary and replaces the peer's active edges.
func (s *Service) Consolidate(ctx context.Context, day string) (ConsolidateResult, error) {
	if s == nil || !s.Enabled() {
		return ConsolidateResult{}, ErrDisabled
	}
	if s.layers == nil {
		return ConsolidateResult{}, ErrUnavailable
	}
	s.consolidateMu.Lock()
	defer s.consolidateMu.Unlock()

	now := s.now()
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	dayStart := today.AddDate(0, 0, -1)
	day = strings.TrimSpace(day)
	if day != "" {
		parsed, err := time.ParseInLocation("2006-01-02", day, loc)
		if err != nil || parsed.Format("2006-01-02") != day {
			return ConsolidateResult{}, fmt.Errorf("%w: day must be YYYY-MM-DD", ErrInvalid)
		}
		dayStart = parsed
	}
	day = dayStart.Format("2006-01-02")
	from, to := dayStart, dayStart.AddDate(0, 0, 1)
	out := ConsolidateResult{Day: day}

	peers, err := s.layers.ConsolidatePeers(ctx, from, to, 500)
	if err != nil {
		return out, fmt.Errorf("memory: consolidate peers: %w", err)
	}
	for _, peer := range peers {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.Peers++
		facts, err := s.layers.FactsTouchedBetween(ctx, peer, from, to, MaxDiaryFacts)
		if err != nil {
			return out, fmt.Errorf("memory: consolidate facts: %w", err)
		}
		chunks, err := s.layers.ChunksBetween(ctx, peer, from, to, MaxDiaryChunks)
		if err != nil {
			return out, fmt.Errorf("memory: consolidate chunks: %w", err)
		}
		if content := buildDiaryContent(facts, chunks); content != "" {
			_, err := s.layers.UpsertDiary(ctx, Diary{
				ChannelID: peer.ChannelID,
				Scope:     peer.Scope,
				PeerID:    peer.PeerID,
				Day:       day,
				Content:   content,
				Decay:     diaryDecay(dayStart, today),
				Status:    StatusActive,
				UpdatedAt: now,
			})
			if err != nil {
				return out, fmt.Errorf("memory: upsert diary: %w", err)
			}
			out.Diaries++
		}
		allFacts, err := s.layers.ActiveFacts(ctx, peer, 500)
		if err != nil {
			return out, fmt.Errorf("memory: consolidate active facts: %w", err)
		}
		edges, err := s.layers.ReplaceEdges(ctx, peer, edgesFromFacts(peer, allFacts, now))
		if err != nil {
			return out, fmt.Errorf("memory: replace edges: %w", err)
		}
		out.Edges += edges
	}
	return out, nil
}

func diaryDecay(dayStart, today time.Time) float64 {
	age := int(today.Sub(dayStart).Hours() / 24)
	if age <= 0 {
		return 1
	}
	d := math.Pow(DefaultDiaryDecay, float64(age))
	if d < MinDiaryDecay {
		return MinDiaryDecay
	}
	if d > 1 {
		return 1
	}
	return d
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func buildDiaryContent(facts []Fact, chunks []Chunk) string {
	var lines []string
	for _, f := range facts {
		if stmt := singleLine(f.Statement); stmt != "" {
			lines = append(lines, "笔记："+clipRunes(stmt, 140))
		}
	}
	for _, c := range chunks {
		if text := singleLine(c.Text); text != "" {
			lines = append(lines, "对话："+clipRunes(text, MaxDiaryExcerptRunes))
		}
	}
	var kept []string
	used := 0
	for _, line := range lines {
		cost := utf8.RuneCountInString(line) + 1
		if used+cost > MaxDiaryRunes {
			if len(kept) == 0 {
				kept = append(kept, clipRunes(line, MaxDiaryRunes))
			}
			break
		}
		kept = append(kept, line)
		used += cost
	}
	return strings.Join(kept, "\n")
}

func edgesFromFacts(peer PeerRef, facts []Fact, now time.Time) []Edge {
	seen := make(map[string]int)
	out := make([]Edge, 0)
	for _, f := range facts {
		src := strings.TrimSpace(f.Subject)
		rel := strings.TrimSpace(f.Predicate)
		dst := strings.TrimSpace(f.Object)
		if src == "" || rel == "" || dst == "" {
			continue
		}
		key := strings.ToLower(src) + "\x00" + strings.ToLower(rel) + "\x00" + strings.ToLower(dst)
		weight := f.Importance
		if weight <= 0 || math.IsNaN(weight) {
			weight = DefaultFactImportance
		}
		if weight > 1 {
			weight = 1
		}
		if idx, ok := seen[key]; ok {
			if weight > out[idx].Weight {
				out[idx].Weight = weight
				out[idx].SourceFactID = f.ID
			}
			continue
		}
		if len(out) >= MaxEdgesPerPeer {
			break
		}
		seen[key] = len(out)
		out = append(out, Edge{
			ChannelID:    peer.ChannelID,
			Scope:        peer.Scope,
			PeerID:       peer.PeerID,
			Src:          src,
			Rel:          rel,
			Dst:          dst,
			Weight:       weight,
			SourceFactID: f.ID,
			Status:       StatusActive,
			CreatedAt:    now,
			UpdatedAt:    now,
		})
	}
	return out
}

// RunConsolidation is the nightly background loop. It catches up yesterday as
// soon as a valid schedule becomes active, then runs once per scheduled minute
// until ctx is cancelled. settings is consulted on every tick so runtime
// config changes apply without a restart.
func (s *Service) RunConsolidation(ctx context.Context, interval time.Duration, settings func() (enabled bool, schedule string)) {
	if s == nil || s.layers == nil || settings == nil {
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}
	var (
		currentExpr string
		sched       cron.Schedule
		next        time.Time
		lastBad     string
	)
	run := func() {
		day := s.now().AddDate(0, 0, -1).Format("2006-01-02")
		res, err := s.Consolidate(ctx, day)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("memory consolidation failed", "day", day, "err", err)
			}
			return
		}
		if res.Peers > 0 || res.Diaries > 0 || res.Edges > 0 {
			s.log.Info("memory consolidation finished", "day", res.Day, "peers", res.Peers, "diaries", res.Diaries, "edges", res.Edges)
		}
	}
	tick := func() {
		enabled, expr := settings()
		expr = strings.TrimSpace(expr)
		if ctx.Err() != nil {
			return
		}
		if !enabled || !s.Enabled() {
			currentExpr = ""
			next = time.Time{}
			lastBad = ""
			return
		}
		if expr != currentExpr {
			parsed, err := cron.Parse(expr)
			if err != nil {
				if lastBad != expr {
					s.log.Warn("memory consolidation schedule invalid", "schedule", expr, "err", err)
					lastBad = expr
				}
				currentExpr = ""
				next = time.Time{}
				return
			}
			currentExpr = expr
			sched = parsed
			lastBad = ""
			run()
			next = sched.Next(s.now())
			return
		}
		if !next.IsZero() && !s.now().Before(next) {
			run()
			next = sched.Next(s.now())
		}
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
