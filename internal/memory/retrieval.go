package memory

import (
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minTermRunes = 2
	maxTermRunes = 24
	maxTerms     = 8
	// A run longer than this is treated as a natural-language phrase and split
	// on common function characters to extract keyword segments.
	splitCJKRunes = 6
)

// cjkStopRunes are common function characters used only to split long CJK
// runs into keyword-sized segments. Short runs are never split.
var cjkStopRunes = map[rune]bool{
	'的': true, '了': true, '吗': true, '呢': true, '啊': true, '吧': true, '呀': true, '哦': true,
	'嗯': true, '啦': true, '嘛': true, '呗': true, '着': true, '过': true, '地': true, '得': true,
	'我': true, '你': true, '您': true, '他': true, '她': true, '它': true, '们': true,
	'是': true, '在': true, '有': true, '和': true, '与': true, '及': true, '或': true,
	'就': true, '都': true, '也': true, '很': true, '还': true, '又': true, '再': true, '不': true, '没': true,
	'这': true, '那': true, '哪': true, '谁': true, '啥': true, '什': true, '么': true, '怎': true, '几': true, '个': true,
}

// ExtractTerms turns a query into lowercase keyword terms. Short queries and
// space/punctuation separated keywords are kept whole; long CJK sentences are
// split on function characters into keyword-sized segments. Terms shorter
// than 2 runes or longer than 24 runes are ignored, duplicates removed, and
// at most 8 terms are returned.
func ExtractTerms(query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	var runs []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			runs = append(runs, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range q {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()

	seen := make(map[string]bool, maxTerms)
	var out []string
	add := func(t string) {
		if len(out) >= maxTerms {
			return
		}
		n := utf8.RuneCountInString(t)
		if n < minTermRunes || n > maxTermRunes || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, run := range runs {
		if len(out) >= maxTerms {
			break
		}
		if utf8.RuneCountInString(run) >= splitCJKRunes && containsHan(run) {
			var seg []rune
			flushSeg := func() {
				if len(seg) > 0 {
					add(string(seg))
					seg = seg[:0]
				}
			}
			for _, r := range run {
				if cjkStopRunes[r] {
					flushSeg()
					continue
				}
				seg = append(seg, r)
			}
			flushSeg()
			continue
		}
		add(run)
	}
	return out
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// IsTrigramTerm reports whether term is long enough for the FTS5 trigram
// index (shorter terms fall back to LIKE).
func IsTrigramTerm(term string) bool {
	return utf8.RuneCountInString(term) >= 3
}

// Cosine returns the cosine similarity of a and b over their common prefix.
// Zero vectors and non-finite results yield 0.
func Cosine(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := 0; i < n; i++ {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	v := dot / (math.Sqrt(na) * math.Sqrt(nb))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// TopKItem is one scored vector-scan candidate.
type TopKItem struct {
	Chunk Chunk
	Score float64
}

// TopK is a bounded min-heap keeping the best k items seen so far; memory is
// O(k) regardless of how many rows are scanned.
type TopK struct {
	k     int
	items []TopKItem
}

func NewTopK(k int) *TopK {
	if k < 0 {
		k = 0
	}
	return &TopK{k: k}
}

func (t *TopK) Len() int { return len(t.items) }

// rankBefore reports whether a ranks ahead of b (higher score, then newer id).
func rankBefore(a, b TopKItem) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.Chunk.ID > b.Chunk.ID
}

// worse reports whether item i ranks behind item j.
func (t *TopK) worse(i, j int) bool {
	return rankBefore(t.items[j], t.items[i])
}

func (t *TopK) up(i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !t.worse(i, p) {
			break
		}
		t.items[i], t.items[p] = t.items[p], t.items[i]
		i = p
	}
}

func (t *TopK) down(i int) {
	n := len(t.items)
	for {
		l, r := 2*i+1, 2*i+2
		worst := i
		if l < n && t.worse(l, worst) {
			worst = l
		}
		if r < n && t.worse(r, worst) {
			worst = r
		}
		if worst == i {
			return
		}
		t.items[i], t.items[worst] = t.items[worst], t.items[i]
		i = worst
	}
}

// Push offers item to the heap, evicting the current worst when full.
func (t *TopK) Push(item TopKItem) {
	if t.k <= 0 {
		return
	}
	if len(t.items) < t.k {
		t.items = append(t.items, item)
		t.up(len(t.items) - 1)
		return
	}
	if !rankBefore(item, t.items[0]) {
		return
	}
	t.items[0] = item
	t.down(0)
}

// Items returns the kept items ordered best first.
func (t *TopK) Items() []TopKItem {
	out := append([]TopKItem(nil), t.items...)
	sort.Slice(out, func(i, j int) bool { return rankBefore(out[i], out[j]) })
	return out
}

// FuseRRF combines ranked id lists with reciprocal rank fusion: each
// occurrence contributes 1/(k + rank) with rank starting at 1. Duplicate ids
// inside one lane count only at their first occurrence.
func FuseRRF(lanes [][]int64, k int) map[int64]float64 {
	if k <= 0 {
		k = DefaultRRFK
	}
	out := make(map[int64]float64)
	for _, lane := range lanes {
		seen := make(map[int64]bool, len(lane))
		for i, id := range lane {
			if id <= 0 || seen[id] {
				continue
			}
			seen[id] = true
			out[id] += 1.0 / float64(k+i+1)
		}
	}
	return out
}

// FormatResult renders a recall result for the model (recall tool output).
func FormatResult(r Result) string {
	switch {
	case r.Disabled:
		return "记忆功能未开启。"
	case r.NoPeer:
		return "无法确定当前会话归属，不能召回记忆。"
	case r.NoTerms:
		return "查询词太短或没有可用的关键词，请换用更具体的关键词再试。"
	case len(r.Hits) == 0 && len(r.Facts) == 0 && len(r.Diaries) == 0 && len(r.Edges) == 0:
		if r.Degraded {
			return "没有找到相关的记忆片段（语义检索暂不可用，本次仅按关键词匹配）。"
		}
		return "没有找到相关的记忆片段。不要编造之前说过的话。"
	}
	header := "以下是从过往对话中召回的片段、笔记、日记与关系（按相关度排序）："
	if r.Degraded {
		header = "以下是按关键词召回到的记忆片段、笔记、日记与关系（语义检索暂不可用）："
	}
	blocks := make([]string, 0, len(r.Facts)+len(r.Diaries)+len(r.Edges)+len(r.Hits))
	for _, f := range r.Facts {
		blocks = append(blocks, formatFact(f))
	}
	for _, d := range r.Diaries {
		blocks = append(blocks, formatDiary(d))
	}
	for _, e := range r.Edges {
		blocks = append(blocks, formatEdge(e))
	}
	for _, h := range r.Hits {
		blocks = append(blocks, formatHit(h))
	}
	var b strings.Builder
	b.WriteString(header)
	budget := MaxReturnRunes - utf8.RuneCountInString(header)
	for i, block := range blocks {
		cost := utf8.RuneCountInString(block) + 2
		if cost > budget {
			if i == 0 && budget > 32 {
				b.WriteString("\n\n")
				b.WriteString(clipRunes(block, budget-8))
				budget = 0
			}
			if i > 0 {
				b.WriteString("\n\n……（更多片段已省略）")
			}
			break
		}
		b.WriteString("\n\n")
		b.WriteString(block)
		budget -= cost
	}
	return b.String()
}

func formatFact(f Fact) string {
	when := "时间未知"
	if !f.CreatedAt.IsZero() {
		when = f.CreatedAt.Local().Format("2006-01-02 15:04")
	}
	text := clipRunes(strings.TrimSpace(f.Statement), MaxFragmentRunes)
	return "[" + when + "]（笔记）\n" + text
}

func formatDiary(d Diary) string {
	when := strings.TrimSpace(d.Day)
	if when == "" && !d.UpdatedAt.IsZero() {
		when = d.UpdatedAt.Local().Format("2006-01-02")
	}
	if when == "" {
		when = "时间未知"
	}
	text := clipRunes(strings.TrimSpace(d.Content), MaxFragmentRunes)
	return "[" + when + "]（日记）\n" + text
}

func formatEdge(e Edge) string {
	when := "时间未知"
	if !e.UpdatedAt.IsZero() {
		when = e.UpdatedAt.Local().Format("2006-01-02")
	}
	return "[" + when + "]（关系）\n" + edgeText(e)
}

func edgeText(e Edge) string {
	return strings.TrimSpace(e.Src) + " —" + strings.TrimSpace(e.Rel) + "→ " + strings.TrimSpace(e.Dst)
}

// FormatFacts renders fact search results for the memory_search tool.
func FormatFacts(facts []Fact) string {
	if len(facts) == 0 {
		return "没有找到相关的记忆笔记。不要编造。"
	}
	header := "以下是记住的笔记与事实（按重要度排序）："
	var b strings.Builder
	b.WriteString(header)
	budget := MaxReturnRunes - utf8.RuneCountInString(header)
	written := 0
	for i, f := range facts {
		text := strings.TrimSpace(f.Statement)
		if text == "" {
			continue
		}
		when := "时间未知"
		if !f.CreatedAt.IsZero() {
			when = f.CreatedAt.Local().Format("2006-01-02 15:04")
		}
		line := "- [" + when + "] " + clipRunes(text, MaxFragmentRunes)
		cost := utf8.RuneCountInString(line) + 1
		if cost > budget {
			if written == 0 && budget > 32 {
				b.WriteString("\n")
				b.WriteString(clipRunes(line, budget-8))
				written++
			} else if written > 0 && i > 0 {
				b.WriteString("\n……（更多笔记已省略）")
			}
			break
		}
		b.WriteString("\n")
		b.WriteString(line)
		budget -= cost
		written++
	}
	if written == 0 {
		return "没有找到相关的记忆笔记。不要编造。"
	}
	return b.String()
}

func formatHit(h Hit) string {
	when := "时间未知"
	if !h.CreatedAt.IsZero() {
		when = h.CreatedAt.Local().Format("2006-01-02 15:04")
	}
	text := clipRunes(strings.TrimSpace(h.Text), MaxFragmentRunes)
	return "[" + when + "]（来源：" + sourceLabel(h.Sources) + "）\n" + text
}

func sourceLabel(sources []string) string {
	var kw, vec bool
	for _, s := range sources {
		switch s {
		case SourceKeyword:
			kw = true
		case SourceVector:
			vec = true
		}
	}
	switch {
	case kw && vec:
		return "关键词+语义"
	case vec:
		return "语义"
	case kw:
		return "关键词"
	default:
		return "关键词"
	}
}

// PromptBlock renders recalled snippets as a <memory> block for the system
// prompt. It returns "" when there is nothing to inject.
func PromptBlock(r Result) string {
	if r.Disabled || r.NoPeer || (len(r.Hits) == 0 && len(r.Facts) == 0 && len(r.Diaries) == 0 && len(r.Edges) == 0) {
		return ""
	}
	lines := make([]string, 0, len(r.Facts)+len(r.Diaries)+len(r.Edges)+len(r.Hits))
	used := 0
	addLine := func(when, label, raw string) bool {
		text := strings.TrimSpace(raw)
		if text == "" {
			return true
		}
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\n", " / ")
		text = clipRunes(text, MaxFragmentRunes)
		line := "- [" + when + "] " + label + text
		cost := utf8.RuneCountInString(line)
		if used+cost > MaxPromptRunes {
			if len(lines) == 0 && MaxPromptRunes > 32 {
				lines = append(lines, clipRunes(line, MaxPromptRunes-8))
			}
			return false
		}
		lines = append(lines, line)
		used += cost
		return true
	}
	for _, f := range r.Facts {
		when := "时间未知"
		if !f.CreatedAt.IsZero() {
			when = f.CreatedAt.Local().Format("2006-01-02 15:04")
		}
		if !addLine(when, "（笔记）", f.Statement) {
			break
		}
	}
	if used < MaxPromptRunes {
		for _, d := range r.Diaries {
			when := strings.TrimSpace(d.Day)
			if when == "" && !d.UpdatedAt.IsZero() {
				when = d.UpdatedAt.Local().Format("2006-01-02")
			}
			if when == "" {
				when = "时间未知"
			}
			if !addLine(when, "（日记）", d.Content) {
				break
			}
		}
	}
	if used < MaxPromptRunes {
		for _, e := range r.Edges {
			when := "时间未知"
			if !e.UpdatedAt.IsZero() {
				when = e.UpdatedAt.Local().Format("2006-01-02")
			}
			if !addLine(when, "（关系）", edgeText(e)) {
				break
			}
		}
	}
	if used < MaxPromptRunes {
		for _, h := range r.Hits {
			when := "时间未知"
			if !h.CreatedAt.IsZero() {
				when = h.CreatedAt.Local().Format("2006-01-02 15:04")
			}
			if !addLine(when, "", h.Text) {
				break
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<memory>\n")
	b.WriteString("以下是从过往对话中召回的片段、笔记、日记与关系（带时间，仅供参考；不确定时不要当作事实）：\n")
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	b.WriteString("</memory>")
	return b.String()
}
