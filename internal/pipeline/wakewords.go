package pipeline

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"peanuts/internal/channel"
)

// Group wake-word engine ported from dsh-qqbot-akane (MIT): the only criterion
// is whether a message calls the bot by name or merely mentions the name as
// part of a larger word. senderName and group history never enter the scan
// text, otherwise nicknames containing a wake word would self-trigger.

const maxScanLength = 2000
const metaTailWindow = 4

// WakeTier distinguishes strong words (trigger on their own) from weak words
// (which additionally need a vocative signal).
type WakeTier string

const (
	WakeTierStrong WakeTier = "strong"
	WakeTierWeak   WakeTier = "weak"
)

// WakeWordTables is the two-level wake word configuration.
type WakeWordTables struct {
	Strong   []string
	Weak     []string
	Excludes []string
}

// WakeHit is a matched wake word. Index is the rune offset in prepared text.
type WakeHit struct {
	Word  string
	Tier  WakeTier
	Index int
}

type compiledWord struct {
	word  string
	lower []rune
	tier  WakeTier
	ascii bool
}

// CompiledWake is an immutable compiled wordlist shared across messages.
type CompiledWake struct {
	words    []compiledWord
	excludes [][]rune
}

var (
	reFaceTag1 = regexp.MustCompile(`\[<face,id=\d+\/?>]`)
	reFaceTag2 = regexp.MustCompile(`<faceType=\d+,faceId="[^"]*",ext="[^"]*">`)
	reAtMarker = regexp.MustCompile(`<@!?\d+>`)
	reURL      = regexp.MustCompile(`(?i)(?:https?|ftp|wss?)://\S+`)
	reWWW      = regexp.MustCompile(`(?i)\bwww\.\S+`)
	reMarkdown = regexp.MustCompile(`[*~#|\[\]<>]`)
)

var sentenceParticles = map[rune]bool{
	'吗': true, '呢': true, '吧': true, '啊': true, '呀': true,
	'哦': true, '噢': true, '哈': true, '嘛': true, '喽': true,
	'哟': true, '嘞': true, '啦': true,
}

var vocatives = map[rune]bool{
	'你': true, '您': true, '能': true, '帮': true, '请': true,
	'在': true, '吗': true, '呢': true, '吧': true, '咋': true,
	'啥': true, '谁': true, '怎': true, '想': true, '问': true,
	'谢': true, '呗': true,
}

func isSentenceParticle(r rune) bool { return sentenceParticles[r] }
func isVocative(r rune) bool         { return vocatives[r] }

func isBoundary(r rune) bool {
	if unicode.IsSpace(r) || r == '\uFEFF' {
		return true
	}
	switch {
	case r >= 0x21 && r <= 0x2F,
		r >= 0x3A && r <= 0x40,
		r >= 0x5B && r <= 0x60,
		r >= 0x7B && r <= 0x7E,
		r >= 0x2010 && r <= 0x2027,
		r >= 0x3000 && r <= 0x303F,
		r >= 0xFF01 && r <= 0xFF20,
		r >= 0xFF5B && r <= 0xFF65,
		r == 0x2605, r == 0x2606:
		return true
	}
	return false
}

// isAddressPunct is BOUNDARY without whitespace: weak words need a punctuation
// or vocative signal right after the name to count as being addressed.
func isAddressPunct(r rune) bool {
	switch {
	case r >= 0x21 && r <= 0x2F,
		r >= 0x3A && r <= 0x40,
		r >= 0x5B && r <= 0x60,
		r >= 0x7B && r <= 0x7E,
		r >= 0x2010 && r <= 0x2027,
		r >= 0x3000 && r <= 0x303F,
		r >= 0xFF01 && r <= 0xFF20,
		r >= 0xFF5B && r <= 0xFF65:
		return true
	}
	return false
}

func isContinuation(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
}

func isASCIIContinuation(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func isASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
			return false
		}
	}
	return true
}

func foldRunes(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = unicode.ToLower(r)
	}
	return rs
}

// maskRegexp blanks every regexp match with spaces, preserving rune length so
// all subsequent stages share one coordinate system.
func maskRegexp(runes []rune, re *regexp.Regexp) []rune {
	s := string(runes)
	for _, loc := range re.FindAllStringIndex(s, -1) {
		start := utf8.RuneCountInString(s[:loc[0]])
		n := utf8.RuneCountInString(s[loc[0]:loc[1]])
		for k := start; k < start+n && k < len(runes); k++ {
			runes[k] = ' '
		}
	}
	return runes
}

func indexRunes(hay, needle []rune, from int) int {
	if len(needle) == 0 {
		return from
	}
	for i := from; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

// maskPaired blanks paired code fences / inline code via indexOf pairing.
// A regex-based lazy match backtracks O(n^2) on unclosed markers plus long
// text; an unclosed marker masks to end of line (inline) or end of text.
func maskPaired(out []rune, marker string, lineBounded bool) []rune {
	mk := []rune(marker)
	from := 0
	for {
		open := indexRunes(out, mk, from)
		if open < 0 {
			return out
		}
		searchFrom := open + len(mk)
		closeIdx := indexRunes(out, mk, searchFrom)
		newline := indexRunes(out, []rune{'\n'}, searchFrom)
		if lineBounded && newline >= 0 && (closeIdx < 0 || closeIdx > newline) {
			// No closing marker on the same line: not inline code, skip it.
			from = searchFrom
			continue
		}
		end := len(out)
		if closeIdx >= 0 {
			end = closeIdx + len(mk)
		}
		for k := open; k < end; k++ {
			out[k] = ' '
		}
		if closeIdx < 0 {
			return out
		}
		from = end
	}
}

func matchFoldAt(text, lower []rune, at int) bool {
	for j, r := range lower {
		if unicode.ToLower(text[at+j]) != r {
			return false
		}
	}
	return true
}

func maskLiteralFold(text, loweredFrag []rune) {
	m := len(loweredFrag)
	if m == 0 {
		return
	}
	for i := 0; i+m <= len(text); {
		if matchFoldAt(text, loweredFrag, i) {
			for k := i; k < i+m; k++ {
				text[k] = ' '
			}
			i += m
		} else {
			i++
		}
	}
}

// PrepareText strips non-speech parts before matching (face tags, @markers,
// code, URLs, markdown) with equal-length masks. Mention nicknames are masked
// too: @ing a member whose nickname contains a wake word is not calling the bot.
func PrepareText(raw string, mentions []channel.Mention) string {
	runes := []rune(raw)
	if len(runes) > maxScanLength {
		runes = runes[:maxScanLength]
	}

	runes = maskRegexp(runes, reFaceTag1)
	runes = maskRegexp(runes, reFaceTag2)
	runes = maskRegexp(runes, reAtMarker)

	runes = maskPaired(runes, "```", false)
	runes = maskPaired(runes, "`", true)
	runes = maskRegexp(runes, reURL)
	runes = maskRegexp(runes, reWWW)
	// '_' stays: it is part of identifiers like user_akane_id and must not
	// split them into standalone words.
	runes = maskRegexp(runes, reMarkdown)

	seen := map[string]bool{}
	var names []string
	for _, m := range mentions {
		for _, name := range []string{m.Nickname, m.Username} {
			v := strings.TrimSpace(name)
			if utf8.RuneCountInString(v) >= 2 && !seen[v] {
				seen[v] = true
				names = append(names, v)
			}
		}
	}
	// Longest names first so "阿茜" is not half-masked by "茜".
	sort.SliceStable(names, func(i, j int) bool {
		li, lj := utf8.RuneCountInString(names[i]), utf8.RuneCountInString(names[j])
		if li != lj {
			return li > lj
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		maskLiteralFold(runes, foldRunes(name))
	}
	return string(runes)
}

// CompileWordlist dedupes and orders the two-level wordlist: strong words
// first, then weak; excludes sorted longest first so "猫罐头" masks before "猫粮".
func CompileWordlist(t WakeWordTables) *CompiledWake {
	c := &CompiledWake{}
	seen := map[string]bool{}
	add := func(list []string, tier WakeTier) {
		for _, raw := range list {
			word := strings.TrimSpace(raw)
			if word == "" {
				continue
			}
			key := string(tier) + ":" + strings.ToLower(word)
			if seen[key] {
				continue
			}
			seen[key] = true
			c.words = append(c.words, compiledWord{
				word:  word,
				lower: foldRunes(word),
				tier:  tier,
				ascii: isASCIIWord(word),
			})
		}
	}
	add(t.Strong, WakeTierStrong)
	add(t.Weak, WakeTierWeak)

	exSeen := map[string]bool{}
	for _, raw := range t.Excludes {
		w := strings.TrimSpace(raw)
		if w == "" || exSeen[w] {
			continue
		}
		exSeen[w] = true
		c.excludes = append(c.excludes, foldRunes(w))
	}
	sort.SliceStable(c.excludes, func(i, j int) bool { return len(c.excludes[i]) > len(c.excludes[j]) })
	return c
}

// HasWakeWords reports whether a word list is configured at all.
func HasWakeWords(t WakeWordTables) bool {
	return len(t.Strong) > 0 || len(t.Weak) > 0
}

func isMetaCommentary(text []rune, after int) bool {
	real := 0
	for i := after; i < len(text) && real < metaTailWindow; i++ {
		r := text[i]
		if isBoundary(r) {
			continue
		}
		if r == '字' || r == '词' {
			return true
		}
		real++
	}
	return false
}

func rightBoundaryOK(text []rune, after int, tier WakeTier) bool {
	if tier == WakeTierStrong {
		if after >= len(text) {
			return true
		}
		r := text[after]
		return isBoundary(r) || isVocative(r)
	}
	if after >= len(text) {
		return false
	}
	if isAddressPunct(text[after]) {
		return true
	}
	k := after
	for k < len(text) && isBoundary(text[k]) {
		k++
	}
	return k < len(text) && isVocative(text[k])
}

// findWord scans leftmost-first for one word. Go's RE2 has no lookaround, so
// the asymmetric latin boundaries from the original are applied explicitly.
func findWord(text []rune, w compiledWord) (WakeHit, bool) {
	n := len(text)
	m := len(w.lower)
	for i := 0; i+m <= n; i++ {
		if !matchFoldAt(text, w.lower, i) {
			continue
		}
		after := i + m
		if w.ascii {
			// Left is conservative: CJK letters count as continuation so
			// "我叫akane" / "喜欢akane的人" do not trigger; a sentence particle
			// right before the name starts a fresh call ("真的吗akane").
			if i > 0 {
				prev := text[i-1]
				if !isSentenceParticle(prev) && isContinuation(prev) {
					continue
				}
			}
			// Right is relaxed: only ASCII continuation blocks, because
			// "akane说话" is the normal way to call someone in a Chinese group.
			if after < n && isASCIIContinuation(text[after]) {
				continue
			}
		} else {
			if i > 0 && !isBoundary(text[i-1]) {
				continue
			}
			// Right boundary only for the shortest, most ambiguous words:
			// single-character strong words and weak words.
			if w.tier == WakeTierWeak || m == 1 {
				if !rightBoundaryOK(text, after, w.tier) {
					continue
				}
			}
		}
		if isMetaCommentary(text, after) {
			i = after - 1
			continue
		}
		return WakeHit{Word: w.word, Tier: w.tier, Index: i}, true
	}
	return WakeHit{}, false
}

// ScanWake masks excludes, then tries strong words before weak words. The
// input must already be passed through PrepareText.
func ScanWake(prepared string, c *CompiledWake) (WakeHit, bool) {
	if c == nil || len(c.words) == 0 {
		return WakeHit{}, false
	}
	text := []rune(prepared)
	for _, ex := range c.excludes {
		maskLiteralFold(text, ex)
	}
	for _, w := range c.words {
		if hit, ok := findWord(text, w); ok {
			return hit, true
		}
	}
	return WakeHit{}, false
}

func textMentionsApp(text, appID string) bool {
	if appID == "" || text == "" {
		return false
	}
	for i := 0; ; {
		idx := strings.Index(text[i:], "<@")
		if idx < 0 {
			return false
		}
		p := i + idx + 2
		if p < len(text) && text[p] == '!' {
			p++
		}
		if strings.HasPrefix(text[p:], appID) {
			q := p + len(appID)
			if q < len(text) && text[q] == '>' {
				return true
			}
		}
		i += idx + 2
	}
}

// isExplicitMention mirrors the mention gate: an explicit @ must not be
// classified as an implicit wake-word hit.
func isExplicitMention(ev channel.Event, appID string) bool {
	if ev.AtBot || ev.RawType == "GROUP_AT_MESSAGE_CREATE" {
		return true
	}
	for _, m := range ev.Mentions {
		if m.IsYou {
			return true
		}
	}
	return textMentionsApp(ev.Text, appID)
}

// WakerOptions configures one waker bound to a bot AppID.
type WakerOptions struct {
	WakeWordTables
	// AppID identifies <@!appId> explicit mention markers in message text.
	AppID string
	// OnHit reports a matched wake word (debug logging).
	OnHit func(WakeHit, channel.Event)
}

// Waker decides whether a group message implicitly calls the bot.
type Waker struct {
	compiled *CompiledWake
	appID    string
	onHit    func(WakeHit, channel.Event)
}

// NewWaker returns nil when the wordlist is empty: callers then skip the
// engine entirely (zero overhead, @ only behavior).
func NewWaker(opts WakerOptions) *Waker {
	compiled := CompileWordlist(opts.WakeWordTables)
	if len(compiled.words) == 0 {
		return nil
	}
	return &Waker{compiled: compiled, appID: opts.AppID, onHit: opts.OnHit}
}

// Match reports whether ev implicitly calls the bot via a wake word. Explicit
// mentions always return false: they are handled by the explicit @ path.
func (w *Waker) Match(ev channel.Event) (WakeHit, bool) {
	if w == nil || w.compiled == nil {
		return WakeHit{}, false
	}
	if isExplicitMention(ev, w.appID) {
		return WakeHit{}, false
	}
	hit, ok := ScanWake(PrepareText(ev.Text, ev.Mentions), w.compiled)
	if !ok {
		return WakeHit{}, false
	}
	if w.onHit != nil {
		w.onHit(hit, ev)
	}
	return hit, true
}
