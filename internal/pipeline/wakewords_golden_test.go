package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"peanuts/internal/channel"
)

// TABLES mirrors akane's R1 acceptance configuration.
func goldenTables() WakeWordTables {
	return WakeWordTables{
		Strong:   []string{"akane", "茜", "茜茜", "猫娘"},
		Weak:     []string{"猫"},
		Excludes: []string{"熊猫", "猫粮", "猫砂", "猫咪", "摸猫", "养猫", "猫爪", "猫meme", "表情包"},
	}
}

func goldenCompiled() *CompiledWake { return CompileWordlist(goldenTables()) }

func goldenHit(text string) bool {
	_, ok := ScanWake(PrepareText(text, nil), goldenCompiled())
	return ok
}

func goldenTier(text string) WakeTier {
	hit, ok := ScanWake(PrepareText(text, nil), goldenCompiled())
	if !ok {
		return ""
	}
	return hit.Tier
}

func TestWakeGoldenAcceptance(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"akane 你觉得呢", true},
		{"我家熊猫好胖", false},
		{"猫，你怎么看", true},
		{"这猫粮多少钱", false},
	}
	for _, tc := range cases {
		if got := goldenHit(tc.text); got != tc.want {
			t.Errorf("%s → %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestWakeGoldenHits(t *testing.T) {
	for _, text := range []string{
		"akane 你觉得呢",
		"AKANE 在吗",
		"akane，你看这个",
		"**akane**",
		"akane",
		"茜，在吗",
		"茜你在吗",
		"茜茜你在吗",
		"茜茜，今天怎么样",
		"茜",
		"猫娘是什么物种",
		"喂，猫娘",
		"猫，你怎么看",
		"猫 你能帮我吗",
		"猫!在吗",
		"这件事，猫你觉得呢",
	} {
		if !goldenHit(text) {
			t.Errorf("%q should hit", text)
		}
	}
}

func TestWakeGoldenMisses(t *testing.T) {
	for _, text := range []string{
		"我家熊猫好胖",
		"这猫粮多少钱",
		"猫砂该换了",
		"她养猫很多年",
		"别摸猫",
		"猫咪真可爱",
		"这个猫meme好笑",
		"发个表情包",
		"看到茜发的那个图了吗",
		"她叫茜茜，不是我",
		"小猫猫",
		"龙猫好看吗",
		"我的猫想你了",
		"猫 这个字怎么写",
		"akane 这个词怎么翻译",
		"user_akane_id 怎么用",
		"我叫akane",
		"分享 https://akane.dev 这个站",
		"www.akane.dev 打不开",
		"用 `akane` 当变量名",
		"```javascript\nconst akane = 1;\n```",
	} {
		if goldenHit(text) {
			t.Errorf("%q should not hit", text)
		}
	}
}

func TestWakeGoldenLatinAsymmetricBoundaries(t *testing.T) {
	for _, text := range []string{
		"akane说话",
		"akane你还知道不断地洗澡啊",
		"akane生成一张图片",
		"akane真可爱",
		"真的吗akane",
		"冲啊akane",
		"行吧akane",
		"对吗？akane",
	} {
		if !goldenHit(text) {
			t.Errorf("%q should hit", text)
		}
	}
	for _, text := range []string{
		"对不对akane",
		"我喜欢akane",
		"她的akane怎么办",
		"我觉得akane说得对",
		"akaneakane",
		"akane123",
	} {
		if goldenHit(text) {
			t.Errorf("%q should not hit", text)
		}
	}
}

func TestWakeGoldenTiers(t *testing.T) {
	if got := goldenTier("猫娘 今天天气不错"); got != WakeTierStrong {
		t.Errorf("strong word tier = %q, want strong", got)
	}
	if got := goldenTier("猫，你怎么看"); got != WakeTierWeak {
		t.Errorf("weak word tier = %q, want weak", got)
	}
	if got := goldenTier("猫 茜 在吗"); got != WakeTierStrong {
		t.Errorf("strong should win over weak, got %q", got)
	}
}

func TestWakeGoldenPrepareText(t *testing.T) {
	raw := "茜 https://akane.dev 看这个 [<face,id=1/>] ```\nakane\n``` 完"
	if got, want := utf8.RuneCountInString(PrepareText(raw, nil)), utf8.RuneCountInString(raw); got != want {
		t.Errorf("prepareText length = %d, want %d (equal-length masks)", got, want)
	}
	if strings.Contains(PrepareText("看 www.akane.dev 吧", nil), "akane") {
		t.Error("masked URL must not keep the wake word")
	}
	long := PrepareText(strings.Repeat("猫", 50000), nil)
	if n := utf8.RuneCountInString(long); n > maxScanLength {
		t.Errorf("truncated length = %d, want <= %d", n, maxScanLength)
	}
	if !goldenHit("这里有个反引号 ` 没闭合\n茜 你在吗") {
		t.Error("unclosed inline marker must only mask to end of line")
	}
}

func TestWakeGoldenMentionMasking(t *testing.T) {
	compiled := goldenCompiled()
	mentions := []channel.Mention{{Nickname: "小茜茜"}}
	if hit, ok := ScanWake(PrepareText("我讨厌小茜茜", mentions), compiled); ok {
		t.Errorf("mentioned nickname should be masked, got %+v", hit)
	}
	// Nickname identical to a wake word: @-ing the bot relies on the explicit
	// mention flag, not on text matching.
	mentions = []channel.Mention{{Nickname: "akane", IsYou: true}}
	if hit, ok := ScanWake(PrepareText("akane 在吗", mentions), compiled); ok {
		t.Errorf("mentioned nickname identical to wake word should be masked, got %+v", hit)
	}
}

func TestWakeGoldenNewWaker(t *testing.T) {
	if w := NewWaker(WakerOptions{}); w != nil {
		t.Error("empty wordlist must return nil waker")
	}
	if HasWakeWords(WakeWordTables{}) {
		t.Error("HasWakeWords on empty tables = true")
	}
	if w := NewWaker(WakerOptions{WakeWordTables: goldenTables()}); w == nil {
		t.Fatal("configured wordlist must return a waker")
	}
	if !HasWakeWords(WakeWordTables{Strong: []string{"akane"}}) {
		t.Error("HasWakeWords with a strong word = false")
	}
}

func TestWakeGoldenExplicitMentionYields(t *testing.T) {
	w := NewWaker(WakerOptions{WakeWordTables: goldenTables(), AppID: "1903697171"})
	if w == nil {
		t.Fatal("waker is nil")
	}
	cases := []struct {
		name string
		ev   channel.Event
		want bool
	}{
		{"GROUP_AT lets explicit path win", channel.Event{RawType: "GROUP_AT_MESSAGE_CREATE", Text: "随便说点什么"}, false},
		{"mention is_you", channel.Event{RawType: "GROUP_MESSAGE_CREATE", Text: "akane", Mentions: []channel.Mention{{IsYou: true}}}, false},
		{"inline <@!appId>", channel.Event{RawType: "GROUP_MESSAGE_CREATE", Text: "<@!1903697171> akane"}, false},
		{"plain wake word", channel.Event{RawType: "GROUP_MESSAGE_CREATE", Text: "akane 在吗"}, true},
	}
	for _, tc := range cases {
		if _, ok := w.Match(tc.ev); ok != tc.want {
			t.Errorf("%s: match = %v, want %v", tc.name, ok, tc.want)
		}
	}
}

func TestWakeGoldenWakerRobustAndOnHit(t *testing.T) {
	// Regex metacharacters in wake words are literals and never panic.
	w := NewWaker(WakerOptions{WakeWordTables: WakeWordTables{Strong: []string{"a.b+c?"}}})
	if w == nil {
		t.Fatal("waker is nil")
	}
	if _, ok := w.Match(channel.Event{}); ok {
		t.Error("zero event must not match")
	}
	if hit, ok := w.Match(channel.Event{RawType: "GROUP_MESSAGE_CREATE", Text: "a.b+c? 在吗"}); !ok || hit.Word != "a.b+c?" {
		t.Errorf("literal metacharacter word: hit=%+v ok=%v", hit, ok)
	}
	var nilW *Waker
	if _, ok := nilW.Match(channel.Event{Text: "akane"}); ok {
		t.Error("nil waker must not match")
	}

	var seen []WakeHit
	w = NewWaker(WakerOptions{
		WakeWordTables: goldenTables(),
		OnHit: func(h WakeHit, _ channel.Event) {
			seen = append(seen, h)
		},
	})
	if _, ok := w.Match(channel.Event{RawType: "GROUP_MESSAGE_CREATE", Text: "茜茜 在吗"}); !ok {
		t.Fatal("expected hit")
	}
	if len(seen) != 1 || seen[0].Word != "茜茜" || seen[0].Tier != WakeTierStrong {
		t.Errorf("onHit = %+v", seen)
	}
}

func TestWakeGoldenPathologicalInputPerformance(t *testing.T) {
	raw := strings.Repeat("猫 http://akane.dev/x `akane` 茜 ", 2500) + "akane"
	if utf8.RuneCountInString(raw) <= 50000 {
		t.Fatalf("test input too short: %d runes", utf8.RuneCountInString(raw))
	}
	start := time.Now()
	if !goldenHit(raw) {
		t.Error("expected hit")
	}
	if d := time.Since(start); d > 30*time.Millisecond {
		t.Errorf("50k input took %v, want < 30ms", d)
	}

	unclosed := strings.Repeat("```", 5000) + "茜"
	start = time.Now()
	if goldenHit(unclosed) {
		t.Error("truncated unclosed fence input should not hit")
	}
	if d := time.Since(start); d > 30*time.Millisecond {
		t.Errorf("unclosed fences took %v, want < 30ms", d)
	}
}

func TestWakeMiddlewareImplicitWords(t *testing.T) {
	noop := func(ctx context.Context, m *Message) error { return nil }
	tables := WakeWordTables{} // disabled initially
	var hits []WakeHit
	w := NewWake(WakeOptions{
		Words: func() WakeWordTables { return tables },
		AppID: func(channelID string) string {
			if channelID == "qq-main" {
				return "1903697171"
			}
			return ""
		},
		OnHit: func(_ string, hit WakeHit, _ channel.Event) { hits = append(hits, hit) },
	})
	run := func(text string, at bool) *Message {
		m := &Message{Ev: groupEvent("we1", "g1", "mem1", text, at), SessionKey: "s1"}
		if err := w.Handle(context.Background(), m, noop); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// Empty wordlist: @ only, behavior unchanged.
	if m := run("akane 在吗", false); !m.Drop {
		t.Fatal("empty wordlist should drop non-@ group message")
	}
	if len(hits) != 0 {
		t.Fatalf("hits without words = %+v", hits)
	}

	// Words appear at runtime (admin settings): next message sees them.
	tables = goldenTables()
	if m := run("akane 你觉得呢", false); m.Drop || m.TriggerText != "akane 你觉得呢" {
		t.Fatalf("wake word group message: drop=%v text=%q", m.Drop, m.TriggerText)
	}
	if len(hits) != 1 || hits[0].Word != "akane" || hits[0].Tier != WakeTierStrong {
		t.Fatalf("hits = %+v", hits)
	}
	if m := run("我家熊猫好胖", false); !m.Drop {
		t.Fatal("excluded fragment should drop")
	}
	if m := run("猫，你怎么看", false); m.Drop || m.TriggerText != "猫，你怎么看" {
		t.Fatalf("weak word with vocative: drop=%v text=%q", m.Drop, m.TriggerText)
	}
	if len(hits) != 2 || hits[1].Tier != WakeTierWeak {
		t.Fatalf("hits = %+v", hits)
	}

	// Explicit @ never fires the implicit onHit callback.
	before := len(hits)
	if m := run("akane 在吗", true); m.Drop {
		t.Fatal("@ message should trigger")
	}
	if len(hits) != before {
		t.Errorf("explicit @ should not invoke OnHit, hits=%+v", hits)
	}

	// Inline <@!appId> counts as explicit even without the AtBot flag.
	if m := run("<@!1903697171> 随便", false); m.Drop {
		t.Fatal("inline <@!appId> should trigger as explicit mention")
	}
	if len(hits) != before {
		t.Errorf("inline explicit mention should not invoke OnHit, hits=%+v", hits)
	}

	// Disabling again (tables cleared) returns to @ only.
	tables = WakeWordTables{}
	if m := run("akane 在吗", false); !m.Drop {
		t.Fatal("cleared wordlist should drop non-@ group message")
	}
}
