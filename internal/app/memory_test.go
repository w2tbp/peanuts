package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/session"
)

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

func TestMemoryBackfillAndAutoRecall(t *testing.T) {
	env := newTestEnv(t, nil)
	if env.app.memoryMgr == nil {
		t.Fatal("expected memory service when memory.enabled defaults true")
	}
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	// turn 1: plain chat, message pair gets backfilled into a chunk
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "我喜欢吃草莓蛋糕", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:我喜欢吃草莓蛋糕" {
		t.Fatalf("turn1 reply = %q", out.Text)
	}
	var sessID string
	waitForCondition(t, 5*time.Second, func() bool {
		sess, err := env.app.db.FindSession(ctx, "qq-main", channel.ScopeC2C, "u1")
		if err != nil {
			return false
		}
		sessID = sess.ID
		cur, err := env.app.db.ChunkCursor(ctx, sess.ID)
		return err == nil && cur > 0
	})

	// turn 2: system prompt carries a <memory> block recalled from turn 1
	env.adapter.events <- c2cEvent("e2", "u1", "u1", "小明", "我喜欢吃什么", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:我喜欢吃什么" {
		t.Fatalf("turn2 reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	sys := calls[1].Messages[0].text()
	mi := strings.Index(sys, "<memory>")
	ci := strings.Index(sys, "[当前会话]")
	if mi < 0 || ci < 0 || mi > ci {
		t.Fatalf("turn2 system prompt missing memory block before [当前会话]: %q", sys)
	}
	if !strings.Contains(sys, "我喜欢吃草莓蛋糕") {
		t.Errorf("turn2 memory block missing recalled text: %q", sys)
	}
	if !strings.Contains(string(calls[1].Tools), `"recall"`) {
		t.Errorf("recall tool missing from specs: %s", calls[1].Tools)
	}

	// turn 3: another peer must not see u1's memory
	env.adapter.events <- c2cEvent("e3", "u2", "u2", "小红", "我喜欢吃什么", "m3")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:我喜欢吃什么" {
		t.Fatalf("turn3 reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 3 {
		t.Fatalf("llm calls = %d, want 3", len(calls))
	}
	u2sys := calls[2].Messages[0].text()
	if strings.Contains(u2sys, "草莓蛋糕") || strings.Contains(u2sys, "<memory>") {
		t.Errorf("u2 prompt leaked u1 memory: %q", u2sys)
	}
	if sessID == "" {
		t.Errorf("u1 session not found")
	}
}

func TestRecallToolEndToEndAndPeerIsolation(t *testing.T) {
	env := newTestEnv(t, nil)
	recallArgs, err := json.Marshal(map[string]any{"query": "草莓蛋糕", "top_k": 3})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		if lastUserText(call.Messages) != "回忆一下" {
			return fakeToolCall{}, false
		}
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "recall", Args: string(recallArgs)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	// seed memory for u1 through a normal turn
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "我喜欢吃草莓蛋糕", "m1")
	waitOutbound(t, env.adapter)
	sess, err := env.app.db.FindSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("find u1 session: %v", err)
	}
	waitForCondition(t, 5*time.Second, func() bool {
		cur, err := env.app.db.ChunkCursor(ctx, sess.ID)
		return err == nil && cur > 0
	})

	// u1 asks the model to use recall: tool output contains the snippet
	env.adapter.events <- c2cEvent("e2", "u1", "u1", "小明", "回忆一下", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:回忆一下" {
		t.Fatalf("u1 reply = %q", out.Text)
	}
	toolResults := func() []string {
		var out []string
		for _, c := range env.llm.callsCopy() {
			for _, m := range c.Messages {
				if m.Role == "tool" {
					out = append(out, m.text())
				}
			}
		}
		return out
	}
	results := toolResults()
	if len(results) == 0 {
		t.Fatal("no tool result recorded")
	}
	last := results[len(results)-1]
	if !strings.Contains(last, "我喜欢吃草莓蛋糕") || !strings.Contains(last, "来源：关键词") {
		t.Fatalf("u1 recall tool result = %q", last)
	}

	// u2 has no memory: recall returns the friendly not-found message
	env.adapter.events <- c2cEvent("e3", "u2", "u2", "小红", "回忆一下", "m3")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:回忆一下" {
		t.Fatalf("u2 reply = %q", out.Text)
	}
	results = toolResults()
	last = results[len(results)-1]
	if strings.Contains(last, "草莓蛋糕") {
		t.Fatalf("u2 recall leaked u1 memory: %q", last)
	}
	if !strings.Contains(last, "没有找到") {
		t.Fatalf("u2 recall result = %q", last)
	}
}

func TestMemoryGroupContextBackfillAndRecall(t *testing.T) {
	env := newTestEnv(t, nil)
	recallArgs, _ := json.Marshal(map[string]any{"query": "草莓蛋糕"})
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		if lastUserText(call.Messages) != "回忆一下" {
			return fakeToolCall{}, false
		}
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "recall", Args: string(recallArgs)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	// untriggered group message becomes context and gets backfilled
	env.adapter.events <- groupEvent("e1", "g1", "u2", "阿强", "大家在聊草莓蛋糕", false, "gm1")
	gkey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	var gsid string
	waitForCondition(t, 5*time.Second, func() bool {
		gs, err := env.app.sessions.Get(ctx, gkey)
		if err != nil {
			return false
		}
		gsid = gs.ID
		cur, err := env.app.db.ChunkCursor(ctx, gs.ID)
		return err == nil && cur > 0
	})
	if gsid == "" {
		t.Fatal("group session not found")
	}

	// group recall sees group context; another group does not
	env.adapter.events <- groupEvent("e2", "g1", "u1", "小明", "回忆一下", true, "gm2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:回忆一下" {
		t.Fatalf("group reply = %q", out.Text)
	}
	var got string
	for _, c := range env.llm.callsCopy() {
		for _, m := range c.Messages {
			if m.Role == "tool" && strings.Contains(m.text(), "草莓蛋糕") && !strings.Contains(m.text(), "回复") {
				got = m.text()
			}
		}
	}
	if !strings.Contains(got, "群友(阿强)：大家在聊草莓蛋糕") {
		t.Fatalf("group recall tool result = %q", got)
	}
}

func TestMemoryDisabledByConfig(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return baseConfigYAML(u) + "memory:\n  enabled: false\n"
	})
	if env.app.memoryMgr == nil {
		t.Fatal("memory service should still be built so memory.enabled can be toggled at runtime")
	}
	recallArgs, _ := json.Marshal(map[string]any{"query": "草莓蛋糕"})
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "recall", Args: string(recallArgs)}, true
	}
	env.llm.mu.Unlock()
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "我喜欢吃草莓蛋糕", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:我喜欢吃草莓蛋糕" {
		t.Fatalf("reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	if !strings.Contains(string(calls[0].Tools), `"recall"`) {
		t.Errorf("recall tool should stay registered when memory disabled: %s", calls[0].Tools)
	}
	var lastTool string
	for _, m := range calls[len(calls)-1].Messages {
		if m.Role == "tool" {
			lastTool = m.text()
		}
	}
	if !strings.Contains(lastTool, "记忆功能未开启") {
		t.Errorf("disabled recall tool result = %q, want 记忆功能未开启", lastTool)
	}
	sess, err := env.app.db.FindSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("find session: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if cur, err := env.app.db.ChunkCursor(ctx, sess.ID); err != nil || cur != 0 {
		t.Fatalf("disabled memory should not backfill: cursor=%d err=%v", cur, err)
	}
}

func lastToolMessage(call llmCall) string {
	for i := len(call.Messages) - 1; i >= 0; i-- {
		if call.Messages[i].Role == "tool" {
			return call.Messages[i].text()
		}
	}
	return ""
}

func systemPrompt(call llmCall) string {
	for _, m := range call.Messages {
		if m.Role == "system" {
			return m.text()
		}
	}
	return ""
}

func TestMemoryNoteSearchForgetEndToEnd(t *testing.T) {
	env := newTestEnv(t, nil)
	noteArgs, _ := json.Marshal(map[string]any{
		"content": "用户喜欢草莓蛋糕", "subject": "用户", "predicate": "喜欢", "object": "草莓蛋糕", "importance": 0.9,
	})
	searchArgs, _ := json.Marshal(map[string]any{"query": "草莓", "top_k": 3})
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		switch lastUserText(call.Messages) {
		case "记一下":
			return fakeToolCall{Name: "memory_note", Args: string(noteArgs)}, true
		case "查一下笔记":
			return fakeToolCall{Name: "memory_search", Args: string(searchArgs)}, true
		}
		return fakeToolCall{}, false
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	// Owner records a note through memory_note.
	env.adapter.events <- c2cEvent("e1", "owner-1", "owner-1", "主人", "记一下", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:记一下" {
		t.Fatalf("note reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("note llm calls = %d, want 2", len(calls))
	}
	if !strings.Contains(string(calls[0].Tools), `"memory_note"`) || !strings.Contains(string(calls[0].Tools), `"memory_search"`) {
		t.Errorf("owner tools missing memory tools: %s", calls[0].Tools)
	}
	toolText := lastToolMessage(calls[len(calls)-1])
	if !strings.Contains(toolText, "已记住") || !strings.Contains(toolText, "#1") || !strings.Contains(toolText, "用户喜欢草莓蛋糕") {
		t.Fatalf("memory_note tool result = %q", toolText)
	}
	stats, err := env.app.MemoryStats(ctx)
	if err != nil || stats.Facts != 1 || stats.FactsActive != 1 {
		t.Fatalf("stats after note = %+v, %v", stats, err)
	}

	// The stored note is recalled into the owner's system prompt.
	env.adapter.events <- c2cEvent("e2", "owner-1", "owner-1", "主人", "草莓蛋糕", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:草莓蛋糕" {
		t.Fatalf("recall reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 3 {
		t.Fatalf("recall llm calls = %d, want 3", len(calls))
	}
	sys := systemPrompt(calls[2])
	if !strings.Contains(sys, "<memory>") || !strings.Contains(sys, "（笔记）用户喜欢草莓蛋糕") {
		t.Errorf("owner prompt missing recalled note: %q", sys)
	}

	// Another member sees neither the note nor the owner-only memory tools.
	env.adapter.events <- c2cEvent("e3", "u1", "u1", "小明", "草莓蛋糕", "m3")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:草莓蛋糕" {
		t.Fatalf("member reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 4 {
		t.Fatalf("member llm calls = %d, want 4", len(calls))
	}
	memberCall := calls[3]
	if msys := systemPrompt(memberCall); strings.Contains(msys, "用户喜欢草莓蛋糕") || strings.Contains(msys, "（笔记）") {
		t.Errorf("member prompt leaked owner note: %q", msys)
	}
	if strings.Contains(string(memberCall.Tools), `"memory_note"`) || strings.Contains(string(memberCall.Tools), `"memory_search"`) {
		t.Errorf("member tools expose owner-only memory tools: %s", memberCall.Tools)
	}
	if !strings.Contains(string(memberCall.Tools), `"recall"`) {
		t.Errorf("member tools missing recall: %s", memberCall.Tools)
	}

	// memory_search returns formatted notes without internal source labels.
	env.adapter.events <- c2cEvent("e4", "owner-1", "owner-1", "主人", "查一下笔记", "m4")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:查一下笔记" {
		t.Fatalf("search reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 6 {
		t.Fatalf("search llm calls = %d, want 6", len(calls))
	}
	toolText = lastToolMessage(calls[len(calls)-1])
	if !strings.Contains(toolText, "以下是记住的笔记与事实") || !strings.Contains(toolText, "用户喜欢草莓蛋糕") {
		t.Errorf("memory_search tool result = %q", toolText)
	}
	if strings.Contains(toolText, "来源") {
		t.Errorf("memory_search leaked source label: %q", toolText)
	}

	// /forget break hides the note from recall and search without calling the LLM.
	beforeLLM := len(env.llm.callsCopy())
	env.adapter.events <- c2cEvent("e5", "owner-1", "owner-1", "主人", "/forget", "m5")
	out := waitOutbound(t, env.adapter)
	if !strings.Contains(out.Text, "已断链") || !strings.Contains(out.Text, "共处理") {
		t.Fatalf("/forget reply = %q", out.Text)
	}
	if got := len(env.llm.callsCopy()); got != beforeLLM {
		t.Errorf("/forget reached llm: calls %d -> %d", beforeLLM, got)
	}
	stats, err = env.app.MemoryStats(ctx)
	if err != nil || stats.Facts != 1 || stats.FactsActive != 0 {
		t.Fatalf("stats after break = %+v, %v", stats, err)
	}
	facts, err := env.app.memoryMgr.SearchFacts(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "owner-1", Text: "草莓", TopK: 3,
	})
	if err != nil || len(facts) != 0 {
		t.Errorf("facts after break = %+v, %v", facts, err)
	}

	// /forget delete requires confirmation, then removes the note and chunks.
	env.adapter.events <- c2cEvent("e6", "owner-1", "owner-1", "主人", "/forget delete", "m6")
	out = waitOutbound(t, env.adapter)
	if !strings.Contains(out.Text, "危险操作") || !strings.Contains(out.Text, "/forget delete confirm") {
		t.Fatalf("delete warning = %q", out.Text)
	}
	if got := len(env.llm.callsCopy()); got != beforeLLM {
		t.Errorf("unconfirmed delete reached llm: %d", got)
	}
	env.adapter.events <- c2cEvent("e7", "owner-1", "owner-1", "主人", "/forget delete confirm", "m7")
	out = waitOutbound(t, env.adapter)
	if !strings.Contains(out.Text, "已彻底删除") {
		t.Fatalf("delete confirm reply = %q", out.Text)
	}
	if got := len(env.llm.callsCopy()); got != beforeLLM {
		t.Errorf("delete reached llm: %d", got)
	}
	stats, err = env.app.MemoryStats(ctx)
	if err != nil || stats.Facts != 0 || stats.FactsActive != 0 {
		t.Fatalf("stats after delete = %+v, %v", stats, err)
	}

	// A later turn works normally and never sees the deleted note.
	env.adapter.events <- c2cEvent("e8", "owner-1", "owner-1", "主人", "草莓蛋糕", "m8")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:草莓蛋糕" {
		t.Fatalf("post-delete reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != beforeLLM+1 {
		t.Fatalf("post-delete llm calls = %d, want %d", len(calls), beforeLLM+1)
	}
	if sys := systemPrompt(calls[len(calls)-1]); strings.Contains(sys, "用户喜欢草莓蛋糕") || strings.Contains(sys, "（笔记）") {
		t.Errorf("deleted note still recalled: %q", sys)
	}
}
