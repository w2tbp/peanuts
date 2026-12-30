package memory

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestExtractTerms(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"a", nil},
		{"天气", []string{"天气"}},
		{"天气 很好", []string{"天气", "很好"}},
		{"Hello, WORLD! hello", []string{"hello", "world"}},
		{"C++ and Go-lang", []string{"and", "go", "lang"}},
		{"我今天去了公园", []string{"今天去", "公园"}},
		{"今天天气怎么样", []string{"今天天气"}},
		{"喜欢什么食物", []string{"喜欢", "食物"}},
		{"a 我 b", nil},
		{"a b c", nil},
		{"2026 计划", []string{"2026", "计划"}},
	}
	for _, tc := range tests {
		got := ExtractTerms(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ExtractTerms(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestExtractTermsMaxAndLength(t *testing.T) {
	got := ExtractTerms("天气 很好 公园 计划 周末 火锅 奶茶 电影 音乐 旅行")
	if len(got) != maxTerms {
		t.Fatalf("got %d terms, want %d: %v", len(got), maxTerms, got)
	}
	got = ExtractTerms(strings.Repeat("x", 30) + " ok")
	if !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("long term should be dropped, got %v", got)
	}
}

func TestIsTrigramTerm(t *testing.T) {
	if IsTrigramTerm("ab") || IsTrigramTerm("天气") {
		t.Errorf("2-rune terms are not trigram eligible")
	}
	if !IsTrigramTerm("abc") || !IsTrigramTerm("天气很") {
		t.Errorf("3-rune terms are trigram eligible")
	}
}

func TestCosine(t *testing.T) {
	if got := Cosine([]float32{1, 0}, []float32{1, 0}); math.Abs(got-1) > 1e-9 {
		t.Errorf("identical = %v", got)
	}
	if got := Cosine([]float32{1, 0}, []float32{0, 1}); math.Abs(got) > 1e-9 {
		t.Errorf("orthogonal = %v", got)
	}
	if got := Cosine([]float32{1, 0}, []float32{-1, 0}); math.Abs(got+1) > 1e-9 {
		t.Errorf("opposite = %v", got)
	}
	if got := Cosine(nil, []float32{1}); got != 0 {
		t.Errorf("empty = %v", got)
	}
	if got := Cosine([]float32{0, 0}, []float32{1, 0}); got != 0 {
		t.Errorf("zero vector = %v", got)
	}
	if got := Cosine([]float32{1, 2, 3}, []float32{1, 2}); math.Abs(got-1) > 1e-9 {
		t.Errorf("common prefix = %v", got)
	}
	if got := Cosine([]float32{float32(math.NaN())}, []float32{1}); got != 0 {
		t.Errorf("NaN = %v", got)
	}
}

func TestTopKMatchesBruteForce(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	for trial := 0; trial < 30; trial++ {
		k := rng.Intn(8) + 1
		n := rng.Intn(40)
		items := make([]TopKItem, n)
		for i := range items {
			// small score domain to force tie-breaking by id
			items[i] = TopKItem{
				Chunk: Chunk{ID: int64(i + 1)},
				Score: math.Round(rng.Float64()*5*10) / 10,
			}
		}
		heap := NewTopK(k)
		for _, it := range items {
			heap.Push(it)
		}
		got := heap.Items()
		want := append([]TopKItem(nil), items...)
		// simple insertion sort using rankBefore
		for i := 1; i < len(want); i++ {
			for j := i; j > 0 && rankBefore(want[j], want[j-1]); j-- {
				want[j], want[j-1] = want[j-1], want[j]
			}
		}
		if len(want) > k {
			want = want[:k]
		}
		if len(got) != len(want) {
			t.Fatalf("trial %d: len %d want %d", trial, len(got), len(want))
		}
		for i := range want {
			if got[i].Chunk.ID != want[i].Chunk.ID || got[i].Score != want[i].Score {
				t.Fatalf("trial %d idx %d: got %+v want %+v", trial, i, got[i], want[i])
			}
		}
	}
	// k <= 0 keeps nothing
	h := NewTopK(0)
	h.Push(TopKItem{Chunk: Chunk{ID: 1}, Score: 1})
	if h.Len() != 0 || len(h.Items()) != 0 {
		t.Errorf("zero k heap should stay empty")
	}
}

func TestFuseRRF(t *testing.T) {
	got := FuseRRF([][]int64{
		{1, 2, 3},
		{2, 4, 2},
	}, 60)
	want := map[int64]float64{
		1: 1.0 / 61.0,
		2: 1.0/62.0 + 1.0/61.0,
		3: 1.0 / 63.0,
		4: 1.0 / 62.0,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for id, w := range want {
		if math.Abs(got[id]-w) > 1e-12 {
			t.Errorf("id %d = %v, want %v", id, got[id], w)
		}
	}
	// default k when <= 0
	def := FuseRRF([][]int64{{5}}, 0)
	if math.Abs(def[5]-1.0/float64(DefaultRRFK+1)) > 1e-12 {
		t.Errorf("default k = %v", def[5])
	}
	// zero/negative ids ignored
	z := FuseRRF([][]int64{{0, -1}}, 10)
	if len(z) != 0 {
		t.Errorf("invalid ids should be ignored: %v", z)
	}
}

func hitAt(id int64, text string, at time.Time, sources ...string) Hit {
	h := Hit{Chunk: Chunk{ID: id, Text: text, CreatedAt: at}, Sources: sources}
	return h
}

func TestFormatResultVariants(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	base := Result{Hits: []Hit{hitAt(1, "喜欢草莓蛋糕", at, SourceKeyword)}}

	if got := FormatResult(Result{Disabled: true}); !strings.Contains(got, "未开启") {
		t.Errorf("disabled = %q", got)
	}
	if got := FormatResult(Result{NoPeer: true}); !strings.Contains(got, "归属") {
		t.Errorf("nopeer = %q", got)
	}
	if got := FormatResult(Result{NoTerms: true}); !strings.Contains(got, "关键词") {
		t.Errorf("noterms = %q", got)
	}
	if got := FormatResult(Result{}); !strings.Contains(got, "没有找到") || strings.Contains(got, "语义检索暂不可用") {
		t.Errorf("empty = %q", got)
	}
	if got := FormatResult(Result{Degraded: true}); !strings.Contains(got, "语义检索暂不可用") {
		t.Errorf("empty degraded = %q", got)
	}

	got := FormatResult(base)
	if !strings.Contains(got, "关键词") || !strings.Contains(got, "草莓蛋糕") {
		t.Errorf("hit format = %q", got)
	}
	dual := FormatResult(Result{Hits: []Hit{hitAt(1, "x", at, SourceKeyword, SourceVector)}})
	if !strings.Contains(dual, "关键词+语义") {
		t.Errorf("dual sources = %q", dual)
	}
	vecOnly := FormatResult(Result{Hits: []Hit{hitAt(1, "x", at, SourceVector)}})
	if !strings.Contains(vecOnly, "（来源：语义）") {
		t.Errorf("vector source = %q", vecOnly)
	}
	deg := FormatResult(Result{Degraded: true, Hits: []Hit{hitAt(1, "x", at, SourceKeyword)}})
	if !strings.Contains(deg, "语义检索暂不可用") || !strings.Contains(deg, "x") {
		t.Errorf("degraded hits = %q", deg)
	}
	// unknown time is labelled
	noTime := FormatResult(Result{Hits: []Hit{hitAt(1, "x", time.Time{})}})
	if !strings.Contains(noTime, "时间未知") {
		t.Errorf("missing time = %q", noTime)
	}
}

func TestFormatResultBudgets(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	big := strings.Repeat("长", MaxFragmentRunes+100)
	hits := make([]Hit, 10)
	for i := range hits {
		hits[i] = hitAt(int64(i+1), big, at, SourceKeyword)
	}
	got := FormatResult(Result{Hits: hits})
	if n := utf8.RuneCountInString(got); n > MaxReturnRunes {
		t.Errorf("result has %d runes, want <= %d", n, MaxReturnRunes)
	}
	if !strings.Contains(got, "更多片段已省略") {
		t.Errorf("expected truncation marker")
	}
	// a single oversized hit is clipped rather than dropped
	one := FormatResult(Result{Hits: []Hit{hitAt(1, big, at, SourceKeyword)}})
	if n := utf8.RuneCountInString(one); n > MaxReturnRunes {
		t.Errorf("single hit has %d runes, want <= %d", n, MaxReturnRunes)
	}
	if !strings.Contains(one, "长") {
		t.Errorf("single hit should still contain clipped text")
	}
}

func TestPromptBlock(t *testing.T) {
	if PromptBlock(Result{}) != "" || PromptBlock(Result{Disabled: true, Hits: []Hit{{Chunk: Chunk{Text: "x"}}}}) != "" || PromptBlock(Result{NoPeer: true, Hits: []Hit{{Chunk: Chunk{Text: "x"}}}}) != "" {
		t.Errorf("expected empty prompt block for no hits/disabled/no peer")
	}
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	block := PromptBlock(Result{Hits: []Hit{
		hitAt(1, "第一行\n第二行", at, SourceKeyword),
		hitAt(2, "   ", at, SourceKeyword),
	}})
	if !strings.HasPrefix(block, "<memory>\n") || !strings.HasSuffix(block, "</memory>") {
		t.Fatalf("block = %q", block)
	}
	if !strings.Contains(block, "第一行 / 第二行") {
		t.Errorf("newlines should collapse: %q", block)
	}
	if strings.Contains(block, "来源") {
		t.Errorf("prompt block should not include source labels: %q", block)
	}

	big := strings.Repeat("长", MaxFragmentRunes+50)
	hits := make([]Hit, 10)
	for i := range hits {
		hits[i] = hitAt(int64(i+1), big, at)
	}
	block = PromptBlock(Result{Hits: hits})
	if n := utf8.RuneCountInString(block); n > MaxPromptRunes+40 {
		t.Errorf("prompt block has %d runes, want ~<= %d", n, MaxPromptRunes)
	}
	// single long hit still yields one clipped line
	block = PromptBlock(Result{Hits: []Hit{hitAt(1, big, at)}})
	if !strings.HasPrefix(block, "<memory>") || !strings.Contains(block, "长") {
		t.Errorf("single block = %q", block)
	}
	if n := utf8.RuneCountInString(block); n > MaxPromptRunes+40 {
		t.Errorf("single block has %d runes", n)
	}
	_ = fmt.Sprint()
}
