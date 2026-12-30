package memory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"peanuts/internal/channel"
)

type fakeFactStore struct {
	mu        sync.Mutex
	nextID    int64
	facts     []Fact
	inserted  []Fact
	queries   []FactQuery
	insertErr error
	searchErr error
	searchN   int
}

func (f *fakeFactStore) InsertFact(_ context.Context, fact Fact) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insertErr != nil {
		return 0, f.insertErr
	}
	f.nextID++
	if fact.ID == 0 {
		fact.ID = f.nextID
	}
	if fact.Status == "" {
		fact.Status = StatusActive
	}
	f.facts = append(f.facts, fact)
	f.inserted = append(f.inserted, fact)
	return fact.ID, nil
}

func (f *fakeFactStore) SearchFacts(_ context.Context, q FactQuery) ([]Fact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchN++
	f.queries = append(f.queries, q)
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	var out []Fact
	for _, fact := range f.facts {
		if fact.ChannelID != q.ChannelID || fact.Scope != q.Scope || fact.PeerID != q.PeerID || fact.Status != StatusActive {
			continue
		}
		hay := strings.ToLower(fact.Statement + " " + fact.Subject + " " + fact.Predicate + " " + fact.Object)
		ok := true
		for _, term := range q.Terms {
			if !strings.Contains(hay, strings.ToLower(term)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, fact)
		}
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

type forgetCall struct {
	channelID string
	scope     channel.Scope
	peerID    string
	mode      ForgetMode
}

type fakeForgetStore struct {
	calls []forgetCall
	res   ForgetResult
	err   error
}

func (f *fakeForgetStore) ForgetPeer(_ context.Context, channelID string, scope channel.Scope, peerID string, mode ForgetMode) (ForgetResult, error) {
	f.calls = append(f.calls, forgetCall{channelID: channelID, scope: scope, peerID: peerID, mode: mode})
	return f.res, f.err
}

func TestAddFactValidationAndDefaults(t *testing.T) {
	ff := &fakeFactStore{}
	now := time.Date(2026, 5, 6, 7, 8, 0, 0, time.UTC)
	svc := NewService(Options{Facts: ff, Now: func() time.Time { return now }})
	ctx := context.Background()

	id, err := svc.AddFact(ctx, Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1",
		Subject: " 用户 ", Predicate: " 喜欢 ", Object: " 草莓蛋糕 ",
		Statement: "  我喜欢吃草莓蛋糕  ",
	})
	if err != nil || id != 1 {
		t.Fatalf("AddFact = %d, %v", id, err)
	}
	if len(ff.inserted) != 1 {
		t.Fatalf("inserted = %+v", ff.inserted)
	}
	f := ff.inserted[0]
	if f.Statement != "我喜欢吃草莓蛋糕" || f.Subject != "用户" || f.Predicate != "喜欢" || f.Object != "草莓蛋糕" {
		t.Errorf("fields not trimmed: %+v", f)
	}
	if f.Confidence != DefaultFactConfidence || f.Importance != DefaultFactImportance || f.Status != StatusActive {
		t.Errorf("defaults = %+v", f)
	}
	if !f.CreatedAt.Equal(now) || !f.UpdatedAt.Equal(now) {
		t.Errorf("timestamps = %v / %v", f.CreatedAt, f.UpdatedAt)
	}

	if _, err := svc.AddFact(ctx, Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1",
		Statement: "高重要度", Confidence: 3, Importance: 9,
	}); err != nil {
		t.Fatalf("AddFact high: %v", err)
	}
	if got := ff.inserted[1]; got.Confidence != 1 || got.Importance != 1 {
		t.Errorf("clamped = %+v", got)
	}

	invalid := []Fact{
		{Scope: channel.ScopeC2C, PeerID: "u1", Statement: "x"},
		{ChannelID: "qq-main", PeerID: "u1", Statement: "x"},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, Statement: "x"},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "   "},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: strings.Repeat("长", MaxFactStatementRunes+1)},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "x", Subject: strings.Repeat("长", MaxFactFieldRunes+1)},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "x", Status: "bogus"},
	}
	for i, tc := range invalid {
		if _, err := svc.AddFact(ctx, tc); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid[%d] err = %v, want ErrInvalid", i, err)
		}
	}
	disabled := NewService(Options{Facts: ff, Enabled: func() bool { return false }})
	if _, err := disabled.AddFact(ctx, Fact{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "x"}); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled err = %v", err)
	}
	noStore := NewService(Options{})
	if _, err := noStore.AddFact(ctx, Fact{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "x"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no store err = %v", err)
	}
}

func TestSearchFactsTermsAttributionAndLimit(t *testing.T) {
	ff := &fakeFactStore{}
	svc := NewService(Options{Facts: ff})
	at := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	for _, fact := range []Fact{
		{ID: 1, ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "喜欢草莓蛋糕", Status: StatusActive, CreatedAt: at},
		{ID: 2, ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u2", Statement: "也喜欢草莓蛋糕", Status: StatusActive, CreatedAt: at},
		{ID: 3, ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Statement: "归档的草莓蛋糕", Status: StatusArchived, CreatedAt: at},
		{ID: 4, ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "u1", Statement: "群里的草莓蛋糕", Status: StatusActive, CreatedAt: at},
	} {
		if _, err := ff.InsertFact(context.Background(), fact); err != nil {
			t.Fatalf("seed fact: %v", err)
		}
	}
	ctx := context.Background()
	got, err := svc.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕"})
	if err != nil || len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("SearchFacts = %+v, %v", got, err)
	}
	last := ff.queries[len(ff.queries)-1]
	if len(last.Terms) != 1 || last.Terms[0] != "草莓蛋糕" || last.Limit != DefaultTopK {
		t.Errorf("fact query = %+v", last)
	}

	before := len(ff.queries)
	if got, err := svc.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "a"}); err != nil || len(got) != 0 {
		t.Errorf("no terms = %+v, %v", got, err)
	}
	if len(ff.queries) != before {
		t.Errorf("no-term query should not reach store")
	}
	if _, err := svc.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓", TopK: 99}); err != nil {
		t.Fatalf("SearchFacts topK: %v", err)
	}
	if lim := ff.queries[len(ff.queries)-1].Limit; lim != MaxTopK {
		t.Errorf("limit = %d, want %d", lim, MaxTopK)
	}
	if _, err := svc.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, Text: "草莓"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing attribution err = %v", err)
	}
	disabled := NewService(Options{Facts: ff, Enabled: func() bool { return false }})
	if _, err := disabled.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓"}); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled err = %v", err)
	}
	noStore := NewService(Options{})
	if _, err := noStore.SearchFacts(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no store err = %v", err)
	}
}

func TestRecallIncludesFactsAndSurvivesFactErrors(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	store := &fakeStore{chunks: []Chunk{{
		ID: 1, ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1",
		Text: "我喜欢吃草莓蛋糕", Status: StatusActive, CreatedAt: at,
	}}}
	ff := &fakeFactStore{facts: []Fact{{
		ID: 7, ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1",
		Statement: "用户对草莓过敏", CreatedAt: at, Status: StatusActive, Importance: 0.9,
	}}}
	svc := NewService(Options{Store: store, Facts: ff})
	ctx := context.Background()
	res, err := svc.Recall(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓"})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(res.Hits) != 1 || len(res.Facts) != 1 || res.Facts[0].ID != 7 {
		t.Fatalf("recall result = %+v", res)
	}
	if rq := ff.queries[len(ff.queries)-1]; rq.PeerID != "u1" || rq.ChannelID != "qq-main" || rq.Scope != channel.ScopeC2C || rq.Limit != DefaultTopK {
		t.Errorf("recall fact query = %+v", rq)
	}
	formatted := FormatResult(res)
	if !strings.Contains(formatted, "（笔记）") || !strings.Contains(formatted, "用户对草莓过敏") || !strings.Contains(formatted, "来源：关键词") {
		t.Errorf("FormatResult = %q", formatted)
	}
	block := PromptBlock(res)
	if !strings.Contains(block, "（笔记）") || !strings.Contains(block, "用户对草莓过敏") || !strings.Contains(block, "草莓蛋糕") {
		t.Errorf("PromptBlock = %q", block)
	}
	if strings.Contains(block, "来源") {
		t.Errorf("PromptBlock leaked source label: %q", block)
	}

	// Fact search failure degrades gracefully: chunks still returned.
	ff.searchErr = errors.New("fact store down")
	res, err = svc.Recall(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓"})
	if err != nil || len(res.Hits) != 1 || len(res.Facts) != 0 {
		t.Fatalf("fact error recall = %+v, %v", res, err)
	}

	// Disabled / no peer / no terms never touch the fact store.
	before := ff.searchN
	disabled := NewService(Options{Store: store, Facts: ff, Enabled: func() bool { return false }})
	if res, _ := disabled.Recall(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓"}); !res.Disabled {
		t.Errorf("disabled recall = %+v", res)
	}
	if res, _ := svc.Recall(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "a"}); !res.NoTerms {
		t.Errorf("no terms recall = %+v", res)
	}
	if res, _ := svc.Recall(ctx, Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, Text: "草莓"}); !res.NoPeer {
		t.Errorf("no peer recall = %+v", res)
	}
	if ff.searchN != before {
		t.Errorf("fact store queried on disabled/no-term/no-peer: %d -> %d", before, ff.searchN)
	}
}

func TestForgetModesAndValidation(t *testing.T) {
	ff := &fakeForgetStore{res: ForgetResult{Chunks: 2, Facts: 1, Diaries: 1, Edges: 3}}
	// Forget must work even when memory is switched off.
	svc := NewService(Options{Forget: ff, Enabled: func() bool { return false }})
	ctx := context.Background()
	base := channel.ScopeC2C

	res, err := svc.Forget(ctx, "qq-main", base, " u1 ", "")
	if err != nil || res != ff.res {
		t.Fatalf("Forget = %+v, %v", res, err)
	}
	if res.Total() != 4 {
		t.Errorf("Total = %d, want 4", res.Total())
	}
	call := ff.calls[len(ff.calls)-1]
	if call.channelID != "qq-main" || call.scope != base || call.peerID != "u1" || call.mode != ForgetBreak {
		t.Errorf("forget call = %+v", call)
	}
	for _, mode := range []ForgetMode{ForgetArchive, ForgetDelete} {
		if _, err := svc.Forget(ctx, "qq-main", base, "u1", mode); err != nil {
			t.Errorf("Forget %s: %v", mode, err)
		}
		if got := ff.calls[len(ff.calls)-1].mode; got != mode {
			t.Errorf("mode = %q, want %q", got, mode)
		}
	}
	if _, err := svc.Forget(ctx, "qq-main", base, "u1", "nuke"); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid mode err = %v", err)
	}
	if _, err := svc.Forget(ctx, "qq-main", base, "  ", ForgetBreak); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty peer err = %v", err)
	}
	noStore := NewService(Options{})
	if _, err := noStore.Forget(ctx, "qq-main", base, "u1", ForgetBreak); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no store err = %v", err)
	}
}

func TestFormatFactsRenderingAndBudget(t *testing.T) {
	if got := FormatFacts(nil); !strings.Contains(got, "没有找到") || !strings.Contains(got, "不要编造") {
		t.Errorf("empty FormatFacts = %q", got)
	}
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	got := FormatFacts([]Fact{
		{ID: 1, Statement: "用户对草莓过敏", CreatedAt: at},
		{ID: 2, Statement: "用户喜欢喝奶茶", CreatedAt: time.Time{}},
	})
	if !strings.Contains(got, "2026-03-04") || !strings.Contains(got, "用户对草莓过敏") || !strings.Contains(got, "时间未知") || !strings.Contains(got, "奶茶") {
		t.Errorf("FormatFacts = %q", got)
	}

	big := strings.Repeat("长", MaxFragmentRunes+50)
	facts := make([]Fact, 10)
	for i := range facts {
		facts[i] = Fact{ID: int64(i + 1), Statement: big, CreatedAt: at}
	}
	got = FormatFacts(facts)
	if n := utf8.RuneCountInString(got); n > MaxReturnRunes {
		t.Errorf("FormatFacts has %d runes, want <= %d", n, MaxReturnRunes)
	}
	if !strings.Contains(got, "长") {
		t.Errorf("clipped facts should still contain text")
	}
}
