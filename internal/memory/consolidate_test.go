package memory

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"peanuts/internal/channel"
)

// fakeLayerStore is an in-memory LayerStore with the same attribution and
// active-status filtering rules as the SQLite implementation.
type fakeLayerStore struct {
	mu         sync.Mutex
	chunks     []Chunk
	facts      []Fact
	diaries    map[string]Diary
	edges      map[string][]Edge
	nextDiary  int64
	nextEdge   int64
	consolidN  int
	searchDErr error
	searchEErr error
	lastDQ     DiaryQuery
	lastEQ     EdgeQuery
}

func layerKey(channelID string, scope channel.Scope, peerID string) string {
	return channelID + "|" + string(scope) + "|" + peerID
}

func (f *fakeLayerStore) ConsolidatePeers(_ context.Context, from, to time.Time, limit int) ([]PeerRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consolidN++
	seen := make(map[PeerRef]bool)
	inRange := func(at time.Time) bool { return !at.Before(from) && at.Before(to) }
	for _, c := range f.chunks {
		if c.Status != StatusActive || !inRange(c.CreatedAt) {
			continue
		}
		seen[PeerRef{ChannelID: c.ChannelID, Scope: c.Scope, PeerID: c.PeerID}] = true
	}
	for _, fact := range f.facts {
		if fact.Status != StatusActive || (!inRange(fact.CreatedAt) && !inRange(fact.UpdatedAt)) {
			continue
		}
		seen[PeerRef{ChannelID: fact.ChannelID, Scope: fact.Scope, PeerID: fact.PeerID}] = true
	}
	out := make([]PeerRef, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ChannelID != out[j].ChannelID {
			return out[i].ChannelID < out[j].ChannelID
		}
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].PeerID < out[j].PeerID
	})
	if limit <= 0 {
		limit = 500
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeLayerStore) ChunksBetween(_ context.Context, peer PeerRef, from, to time.Time, limit int) ([]Chunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Chunk
	for _, c := range f.chunks {
		if c.Status != StatusActive || c.ChannelID != peer.ChannelID || c.Scope != peer.Scope || c.PeerID != peer.PeerID {
			continue
		}
		if c.CreatedAt.Before(from) || !c.CreatedAt.Before(to) {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Importance != out[j].Importance {
			return out[i].Importance > out[j].Importance
		}
		return out[i].ID > out[j].ID
	})
	if limit <= 0 {
		limit = 50
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeLayerStore) FactsTouchedBetween(_ context.Context, peer PeerRef, from, to time.Time, limit int) ([]Fact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inRange := func(at time.Time) bool { return !at.Before(from) && at.Before(to) }
	var out []Fact
	for _, fact := range f.facts {
		if fact.Status != StatusActive || fact.ChannelID != peer.ChannelID || fact.Scope != peer.Scope || fact.PeerID != peer.PeerID {
			continue
		}
		if !inRange(fact.CreatedAt) && !inRange(fact.UpdatedAt) {
			continue
		}
		out = append(out, fact)
	}
	sortFacts(out)
	if limit <= 0 {
		limit = 100
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeLayerStore) ActiveFacts(_ context.Context, peer PeerRef, limit int) ([]Fact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Fact
	for _, fact := range f.facts {
		if fact.Status != StatusActive || fact.ChannelID != peer.ChannelID || fact.Scope != peer.Scope || fact.PeerID != peer.PeerID {
			continue
		}
		out = append(out, fact)
	}
	sortFacts(out)
	if limit <= 0 {
		limit = 200
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sortFacts(out []Fact) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Importance != out[j].Importance {
			return out[i].Importance > out[j].Importance
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID > out[j].ID
	})
}

func (f *fakeLayerStore) UpsertDiary(_ context.Context, d Diary) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.ChannelID == "" || d.Scope == "" || strings.TrimSpace(d.PeerID) == "" || d.Day == "" || strings.TrimSpace(d.Content) == "" {
		return 0, ErrInvalid
	}
	if f.diaries == nil {
		f.diaries = make(map[string]Diary)
	}
	key := layerKey(d.ChannelID, d.Scope, d.PeerID) + "|" + d.Day
	if old, ok := f.diaries[key]; ok {
		d.ID = old.ID
		if d.CreatedAt.IsZero() {
			d.CreatedAt = old.CreatedAt
		}
	} else {
		f.nextDiary++
		d.ID = f.nextDiary
		if d.CreatedAt.IsZero() {
			d.CreatedAt = d.UpdatedAt
		}
	}
	if d.Decay <= 0 {
		d.Decay = 1
	}
	if d.Status == "" {
		d.Status = StatusActive
	}
	f.diaries[key] = d
	return d.ID, nil
}

func (f *fakeLayerStore) SearchDiaries(_ context.Context, q DiaryQuery) ([]Diary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastDQ = q
	if f.searchDErr != nil {
		return nil, f.searchDErr
	}
	if q.ChannelID == "" || q.Scope == "" || q.PeerID == "" || len(q.Terms) == 0 {
		return nil, nil
	}
	var out []Diary
	for _, d := range f.diaries {
		if d.ChannelID != q.ChannelID || d.Scope != q.Scope || d.PeerID != q.PeerID || d.Status != StatusActive {
			continue
		}
		hay := strings.ToLower(d.Content)
		ok := true
		for _, term := range q.Terms {
			if !strings.Contains(hay, strings.ToLower(term)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day > out[j].Day
		}
		if out[i].Decay != out[j].Decay {
			return out[i].Decay > out[j].Decay
		}
		return out[i].ID > out[j].ID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (f *fakeLayerStore) ReplaceEdges(_ context.Context, peer PeerRef, edges []Edge) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if peer.ChannelID == "" || peer.Scope == "" || strings.TrimSpace(peer.PeerID) == "" {
		return 0, ErrInvalid
	}
	if f.edges == nil {
		f.edges = make(map[string][]Edge)
	}
	key := layerKey(peer.ChannelID, peer.Scope, peer.PeerID)
	kept := f.edges[key][:0]
	for _, e := range f.edges[key] {
		if e.Status != StatusActive {
			kept = append(kept, e)
		}
	}
	n := 0
	for _, e := range edges {
		if strings.TrimSpace(e.Src) == "" || strings.TrimSpace(e.Rel) == "" || strings.TrimSpace(e.Dst) == "" {
			continue
		}
		f.nextEdge++
		e.ID = f.nextEdge
		e.ChannelID = peer.ChannelID
		e.Scope = peer.Scope
		e.PeerID = peer.PeerID
		if e.Status == "" {
			e.Status = StatusActive
		}
		if e.Weight <= 0 {
			e.Weight = 1
		}
		if e.CreatedAt.IsZero() {
			e.CreatedAt = e.UpdatedAt
		}
		kept = append(kept, e)
		n++
	}
	f.edges[key] = kept
	return n, nil
}

func (f *fakeLayerStore) SearchEdges(_ context.Context, q EdgeQuery) ([]Edge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastEQ = q
	if f.searchEErr != nil {
		return nil, f.searchEErr
	}
	if q.ChannelID == "" || q.Scope == "" || q.PeerID == "" || len(q.Terms) == 0 {
		return nil, nil
	}
	key := layerKey(q.ChannelID, q.Scope, q.PeerID)
	var out []Edge
	for _, e := range f.edges[key] {
		if e.Status != StatusActive {
			continue
		}
		hay := strings.ToLower(e.Src + " " + e.Rel + " " + e.Dst)
		ok := true
		for _, term := range q.Terms {
			if !strings.Contains(hay, strings.ToLower(term)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (f *fakeLayerStore) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.consolidN
}

func (f *fakeLayerStore) diary(day string, peer PeerRef) (Diary, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.diaries[layerKey(peer.ChannelID, peer.Scope, peer.PeerID)+"|"+day]
	return d, ok
}

func (f *fakeLayerStore) edgeCount(peer PeerRef) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.edges[layerKey(peer.ChannelID, peer.Scope, peer.PeerID)] {
		if e.Status == StatusActive {
			n++
		}
	}
	return n
}

func c2cRef(ch, peer string) PeerRef {
	return PeerRef{ChannelID: ch, Scope: channel.ScopeC2C, PeerID: peer}
}

func TestConsolidateBuildsDiaryAndEdges(t *testing.T) {
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
	day1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	at := func(hour int) time.Time { return day1.Add(time.Duration(hour) * time.Hour) }
	u1 := c2cRef("qq-main", "u1")
	layers := &fakeLayerStore{
		chunks: []Chunk{
			{ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "聊到周末想买草莓蛋糕", Status: StatusActive, CreatedAt: at(12)},
			{ID: 2, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "前一天的话", Status: StatusActive, CreatedAt: day1.Add(-time.Hour)},
			{ID: 3, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "已归档的对话", Status: StatusArchived, CreatedAt: at(13)},
		},
		facts: []Fact{
			{ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "用户喜欢草莓蛋糕", Subject: "用户", Predicate: "喜欢", Object: "草莓蛋糕", Importance: 0.9, Status: StatusActive, CreatedAt: at(10), UpdatedAt: at(10)},
			{ID: 2, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "重复的旧笔记", Subject: "用户", Predicate: "喜欢", Object: "草莓蛋糕", Importance: 0.4, Status: StatusActive, CreatedAt: day1.AddDate(0, 0, -20), UpdatedAt: day1.AddDate(0, 0, -20)},
			{ID: 3, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "用户住在上海", Subject: "用户", Predicate: "住在", Object: "上海", Importance: 0.6, Status: StatusActive, CreatedAt: day1.AddDate(0, 0, -5), UpdatedAt: at(11)},
			{ID: 4, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "只记了一句话没有三元组", Importance: 0.3, Status: StatusActive, CreatedAt: at(14), UpdatedAt: at(14)},
			{ID: 5, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "归档笔记", Subject: "用户", Predicate: "讨厌", Object: "苦瓜", Importance: 1, Status: StatusArchived, CreatedAt: at(15), UpdatedAt: at(15)},
			// u2 has no activity on day1; consolidation must not touch it.
			{ID: 6, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: "u2", Statement: "u2 的旧笔记", Subject: "u2", Predicate: "喜欢", Object: "茶", Importance: 0.5, Status: StatusActive, CreatedAt: day1.AddDate(0, 0, -10), UpdatedAt: day1.AddDate(0, 0, -10)},
		},
	}
	svc := NewService(Options{Layers: layers, Now: func() time.Time { return now }, Logger: discardLogger()})
	ctx := context.Background()

	res, err := svc.Consolidate(ctx, "")
	if err != nil {
		t.Fatalf("Consolidate: %v", err)
	}
	if res.Day != "2026-06-01" || res.Peers != 1 || res.Diaries != 1 || res.Edges != 2 {
		t.Fatalf("result = %+v", res)
	}
	d, ok := layers.diary("2026-06-01", u1)
	if !ok {
		t.Fatal("missing diary for u1")
	}
	for _, want := range []string{"笔记：用户喜欢草莓蛋糕", "笔记：用户住在上海", "笔记：只记了一句话没有三元组", "对话：聊到周末想买草莓蛋糕"} {
		if !strings.Contains(d.Content, want) {
			t.Errorf("diary content missing %q: %q", want, d.Content)
		}
	}
	for _, unwanted := range []string{"前一天的话", "已归档的对话", "归档笔记"} {
		if strings.Contains(d.Content, unwanted) {
			t.Errorf("diary content leaked %q: %q", unwanted, d.Content)
		}
	}
	if d.Status != StatusActive || math.Abs(d.Decay-0.95) > 1e-9 || !d.UpdatedAt.Equal(now) {
		t.Errorf("diary metadata = %+v", d)
	}
	if _, ok := layers.diary("2026-06-01", c2cRef("qq-main", "u2")); ok {
		t.Error("inactive peer got a diary")
	}

	edges, err := layers.SearchEdges(ctx, EdgeQuery{
		ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Terms: []string{"用户"}, Limit: 10,
	})
	if err != nil || len(edges) != 2 {
		t.Fatalf("edges = %+v, %v", edges, err)
	}
	if edges[0].Dst != "草莓蛋糕" || edges[0].Weight != 0.9 || edges[0].SourceFactID != 1 {
		t.Errorf("top edge = %+v", edges[0])
	}
	if edges[1].Dst != "上海" || edges[1].Weight != 0.6 || edges[1].SourceFactID != 3 {
		t.Errorf("second edge = %+v", edges[1])
	}

	// Re-running the same day is idempotent: same diary row, same active edge set.
	res2, err := svc.Consolidate(ctx, "2026-06-01")
	if err != nil {
		t.Fatalf("Consolidate replay: %v", err)
	}
	if res2 != res {
		t.Errorf("replay result = %+v, want %+v", res2, res)
	}
	d2, ok := layers.diary("2026-06-01", u1)
	if !ok || d2.ID != d.ID || d2.Content != d.Content || !d2.CreatedAt.Equal(d.CreatedAt) {
		t.Errorf("replay diary = %+v, want ID %d", d2, d.ID)
	}
	if layers.edgeCount(u1) != 2 {
		t.Errorf("edges after replay = %d", layers.edgeCount(u1))
	}

	// An explicit earlier day builds that day's diary with stronger decay.
	res3, err := svc.Consolidate(ctx, "2026-05-31")
	if err != nil {
		t.Fatalf("Consolidate 05-31: %v", err)
	}
	if res3.Day != "2026-05-31" || res3.Diaries != 1 {
		t.Fatalf("05-31 result = %+v", res3)
	}
	d3, ok := layers.diary("2026-05-31", u1)
	if !ok || !strings.Contains(d3.Content, "前一天的话") {
		t.Fatalf("05-31 diary = %+v", d3)
	}
	if want := math.Pow(0.95, 2); math.Abs(d3.Decay-want) > 1e-9 {
		t.Errorf("05-31 decay = %v, want %v", d3.Decay, want)
	}

	for _, bad := range []string{"2026-6-1", "2026-06-31", "yesterday", "2026/06/01"} {
		if _, err := svc.Consolidate(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("day %q err = %v, want ErrInvalid", bad, err)
		}
	}
	disabled := NewService(Options{Layers: layers, Enabled: func() bool { return false }, Logger: discardLogger()})
	if _, err := disabled.Consolidate(ctx, ""); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled err = %v", err)
	}
	if _, err := NewService(Options{Logger: discardLogger()}).Consolidate(ctx, ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no layers err = %v", err)
	}
}

func TestDiaryDecayAndContentHelpers(t *testing.T) {
	today := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	if got := diaryDecay(today, today); got != 1 {
		t.Errorf("age 0 decay = %v", got)
	}
	if got := diaryDecay(today.AddDate(0, 0, -1), today); math.Abs(got-0.95) > 1e-9 {
		t.Errorf("age 1 decay = %v", got)
	}
	if got := diaryDecay(today.AddDate(0, 0, -400), today); got != MinDiaryDecay {
		t.Errorf("old decay = %v, want %v", got, MinDiaryDecay)
	}

	if got := buildDiaryContent(nil, nil); got != "" {
		t.Errorf("empty content = %q", got)
	}
	got := buildDiaryContent(
		[]Fact{{Statement: "  多行\n  语句\t合并  "}},
		[]Chunk{{Text: strings.Repeat("长", MaxDiaryExcerptRunes+50)}},
	)
	lines := strings.Split(got, "\n")
	if len(lines) != 2 || lines[0] != "笔记：多行 语句 合并" {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.HasPrefix(lines[1], "对话：") || utf8.RuneCountInString(lines[1]) != 3+MaxDiaryExcerptRunes {
		t.Errorf("dialogue line = %q (%d runes)", lines[1], utf8.RuneCountInString(lines[1]))
	}
	many := make([]Fact, 20)
	for i := range many {
		many[i] = Fact{Statement: "笔记" + strings.Repeat("长", 60)}
	}
	clipped := buildDiaryContent(many, nil)
	if n := utf8.RuneCountInString(clipped); n > MaxDiaryRunes {
		t.Errorf("diary content %d runes, want <= %d", n, MaxDiaryRunes)
	}
	oversized := buildDiaryContent([]Fact{{Statement: strings.Repeat("长", 500)}}, nil)
	if n := utf8.RuneCountInString(oversized); n > MaxDiaryRunes || !strings.HasPrefix(oversized, "笔记：") {
		t.Errorf("oversized single line = %d runes", n)
	}
}

func TestEdgesFromFactsDedupeClampAndSkip(t *testing.T) {
	now := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	peer := c2cRef("qq-main", "u1")
	edges := edgesFromFacts(peer, []Fact{
		{ID: 1, Subject: "用户", Predicate: "喜欢", Object: "草莓", Importance: 0.4},
		{ID: 2, Subject: " 用户 ", Predicate: "喜欢", Object: "草莓", Importance: 0.8},
		{ID: 3, Subject: "用户", Predicate: "喜欢", Object: "草莓", Importance: 0.6},
		{ID: 4, Subject: "用户", Predicate: "没有宾语", Importance: 1},
		{ID: 5, Subject: "用户", Predicate: "超重要", Object: "某物", Importance: 9},
		{ID: 6, Subject: "用户", Predicate: "零权重", Object: "某物"},
	}, now)
	if len(edges) != 3 {
		t.Fatalf("edges = %+v", edges)
	}
	if edges[0].Weight != 0.8 || edges[0].SourceFactID != 2 || edges[0].Status != StatusActive {
		t.Errorf("dedupe winner = %+v", edges[0])
	}
	if edges[1].Weight != 1 || edges[2].Weight != DefaultFactImportance {
		t.Errorf("clamped weights = %v / %v", edges[1].Weight, edges[2].Weight)
	}
	if !edges[0].CreatedAt.Equal(now) || !edges[0].UpdatedAt.Equal(now) || edges[0].PeerID != "u1" {
		t.Errorf("edge metadata = %+v", edges[0])
	}

	many := make([]Fact, MaxEdgesPerPeer+5)
	for i := range many {
		many[i] = Fact{ID: int64(i + 1), Subject: "a", Predicate: "b", Object: string(rune('a'+i%26)) + time.Unix(int64(i), 0).Format("05")}
	}
	if got := edgesFromFacts(peer, many, now); len(got) != MaxEdgesPerPeer {
		t.Errorf("capped edges = %d, want %d", len(got), MaxEdgesPerPeer)
	}
}

func TestRecallIncludesDiariesAndEdges(t *testing.T) {
	at := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	u1 := c2cRef("qq-main", "u1")
	store := &fakeStore{chunks: []Chunk{
		activeChunk(1, u1.ChannelID, u1.Scope, u1.PeerID, "s1", 1, 2, "我喜欢草莓蛋糕", at),
	}}
	ff := &fakeFactStore{facts: []Fact{
		{ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Statement: "用户喜欢草莓蛋糕", Status: StatusActive, CreatedAt: at},
	}}
	layers := &fakeLayerStore{
		diaries: map[string]Diary{
			layerKey(u1.ChannelID, u1.Scope, u1.PeerID) + "|2026-06-01": {
				ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID,
				Day: "2026-06-01", Content: "笔记：用户喜欢草莓蛋糕", Decay: 0.95, Status: StatusActive, UpdatedAt: at,
			},
			layerKey(u1.ChannelID, u1.Scope, "u2") + "|2026-06-01": {
				ID: 2, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: "u2",
				Day: "2026-06-01", Content: "笔记：u2 也喜欢草莓蛋糕", Decay: 0.95, Status: StatusActive, UpdatedAt: at,
			},
		},
		edges: map[string][]Edge{
			layerKey(u1.ChannelID, u1.Scope, u1.PeerID): {
				{ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Src: "用户", Rel: "喜欢", Dst: "草莓蛋糕", Weight: 0.9, Status: StatusActive, UpdatedAt: at},
			},
		},
	}
	svc := NewService(Options{Store: store, Facts: ff, Layers: layers, Logger: discardLogger()})
	res, err := svc.Recall(context.Background(), Query{
		ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "草莓蛋糕",
	})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(res.Facts) != 1 || len(res.Diaries) != 1 || len(res.Edges) != 1 || len(res.Hits) != 1 {
		t.Fatalf("result counts = facts %d diaries %d edges %d hits %d", len(res.Facts), len(res.Diaries), len(res.Edges), len(res.Hits))
	}
	if res.Diaries[0].PeerID != u1.PeerID || res.Edges[0].PeerID != u1.PeerID {
		t.Errorf("peer isolation breached: %+v / %+v", res.Diaries, res.Edges)
	}
	if layers.lastDQ.ChannelID != u1.ChannelID || layers.lastDQ.Scope != u1.Scope || layers.lastDQ.PeerID != u1.PeerID {
		t.Errorf("diary query attribution = %+v", layers.lastDQ)
	}
	if layers.lastEQ.ChannelID != u1.ChannelID || layers.lastEQ.Scope != u1.Scope || layers.lastEQ.PeerID != u1.PeerID {
		t.Errorf("edge query attribution = %+v", layers.lastEQ)
	}

	out := FormatResult(res)
	for _, want := range []string{"（笔记）", "（日记）", "（关系）", "用户 —喜欢→ 草莓蛋糕", "[2026-06-01]（日记）"} {
		if !strings.Contains(out, want) {
			t.Errorf("FormatResult missing %q:\n%s", want, out)
		}
	}
	block := PromptBlock(res)
	for _, want := range []string{"<memory>", "（笔记）", "（日记）", "（关系）", "用户 —喜欢→ 草莓蛋糕"} {
		if !strings.Contains(block, want) {
			t.Errorf("PromptBlock missing %q:\n%s", want, block)
		}
	}

	// Diary/edge search failures degrade gracefully and keep the other layers.
	layers.searchDErr = errors.New("diary boom")
	layers.searchEErr = errors.New("edge boom")
	res, err = svc.Recall(context.Background(), Query{
		ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "草莓蛋糕",
	})
	if err != nil {
		t.Fatalf("Recall with layer errors: %v", err)
	}
	if len(res.Diaries) != 0 || len(res.Edges) != 0 || len(res.Facts) != 1 || len(res.Hits) != 1 {
		t.Errorf("degraded counts = %+v", res)
	}
	// Cancellation is surfaced rather than swallowed.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Recall(ctx, Query{
		ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "草莓蛋糕",
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled Recall err = %v", err)
	}
}

func TestFormatOnlyDiaryOrEdgeNotTreatedAsEmpty(t *testing.T) {
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	diaryOnly := Result{Diaries: []Diary{{Day: "2026-06-01", Content: "笔记：喜欢草莓", UpdatedAt: at}}}
	if got := FormatResult(diaryOnly); !strings.Contains(got, "（日记）") || strings.Contains(got, "没有找到") {
		t.Errorf("diary-only FormatResult = %q", got)
	}
	if got := PromptBlock(diaryOnly); !strings.Contains(got, "（日记）") {
		t.Errorf("diary-only PromptBlock = %q", got)
	}
	edgeOnly := Result{Edges: []Edge{{Src: "用户", Rel: "喜欢", Dst: "草莓", UpdatedAt: at}}}
	if got := FormatResult(edgeOnly); !strings.Contains(got, "用户 —喜欢→ 草莓") || strings.Contains(got, "没有找到") {
		t.Errorf("edge-only FormatResult = %q", got)
	}
	if got := PromptBlock(edgeOnly); !strings.Contains(got, "（关系）") {
		t.Errorf("edge-only PromptBlock = %q", got)
	}
	unknownDay := Result{Diaries: []Diary{{Content: "无日期日记"}}}
	if got := FormatResult(unknownDay); !strings.Contains(got, "[时间未知]（日记）") {
		t.Errorf("unknown diary day = %q", got)
	}
	unknownEdge := Result{Edges: []Edge{{Src: "a", Rel: "r", Dst: "b"}}}
	if got := FormatResult(unknownEdge); !strings.Contains(got, "[时间未知]（关系）") {
		t.Errorf("unknown edge time = %q", got)
	}
}

func TestRunConsolidationCatchUpScheduleAndCancel(t *testing.T) {
	var (
		mu      sync.Mutex
		now     = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
		enabled = false
		expr    = "* * * * *"
	)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	settings := func() (bool, string) {
		mu.Lock()
		defer mu.Unlock()
		return enabled, expr
	}
	u1 := c2cRef("qq-main", "u1")
	layers := &fakeLayerStore{
		chunks: []Chunk{
			{ID: 1, ChannelID: u1.ChannelID, Scope: u1.Scope, PeerID: u1.PeerID, Text: "昨天的对话", Status: StatusActive, CreatedAt: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)},
		},
	}
	svc := NewService(Options{Layers: layers, Now: clock, Logger: discardLogger()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.RunConsolidation(ctx, 10*time.Millisecond, settings)
		close(done)
	}()

	// Disabled: periodic ticks do nothing.
	time.Sleep(40 * time.Millisecond)
	if layers.calls() != 0 {
		t.Fatalf("consolidation ran while disabled")
	}

	// Enabling with a valid schedule triggers an immediate catch-up run.
	mu.Lock()
	enabled = true
	mu.Unlock()
	waitFor(t, 2*time.Second, func() bool { return layers.calls() >= 1 })
	if d, ok := layers.diary("2026-06-01", u1); !ok || !strings.Contains(d.Content, "昨天的对话") {
		t.Errorf("catch-up diary = %+v", d)
	}

	// Before the next scheduled minute no additional run happens.
	time.Sleep(40 * time.Millisecond)
	if got := layers.calls(); got != 1 {
		t.Errorf("calls before schedule due = %d, want 1", got)
	}

	// Advancing the clock past the next minute fires the scheduled run.
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	waitFor(t, 2*time.Second, func() bool { return layers.calls() >= 2 })

	// Changing the schedule resets the timer; an invalid expression is
	// tolerated without crashing and must not run consolidation.
	mu.Lock()
	expr = "not a cron"
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	before := layers.calls()
	time.Sleep(40 * time.Millisecond)
	if layers.calls() != before {
		t.Errorf("invalid schedule still ran consolidation")
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	if layers.calls() != before {
		t.Errorf("invalid schedule fired after time advanced")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunConsolidation did not stop after cancel")
	}
}

func TestRunConsolidationNoopWithoutLayersOrSettings(t *testing.T) {
	ctx := context.Background()
	called := false
	NewService(Options{Logger: discardLogger()}).RunConsolidation(ctx, time.Millisecond, func() (bool, string) {
		called = true
		return true, "* * * * *"
	})
	if called {
		t.Error("nil layers should return before reading settings")
	}
	done := make(chan struct{})
	go func() {
		NewService(Options{Layers: &fakeLayerStore{}, Logger: discardLogger()}).RunConsolidation(ctx, time.Millisecond, nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("nil settings should return immediately")
	}
}
