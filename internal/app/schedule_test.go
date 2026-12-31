package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/pipeline"
	"peanuts/internal/schedule"
	"peanuts/internal/server"
	"peanuts/internal/session"
	"peanuts/internal/usage"
)

func TestAppScheduleJobsAdminAndRunners(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := context.Background()

	jobs, err := a.ListJobs(ctx)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("initial jobs = %+v err=%v", jobs, err)
	}

	// Cleanup job runs and reports a summary.
	clean, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindCleanup,
		Spec: &server.JobSpecView{Trigger: schedule.TriggerInterval, Every: "1h"},
	})
	if err != nil {
		t.Fatalf("CreateJob cleanup: %v", err)
	}
	if clean.ID == "" || !clean.Enabled || clean.NextRunAt == nil || clean.Kind != schedule.KindCleanup {
		t.Fatalf("cleanup view = %+v", clean)
	}
	res, err := a.RunJob(ctx, clean.ID)
	if err != nil {
		t.Fatalf("RunJob cleanup: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "清理过期媒体") || !strings.Contains(res.Summary, "0 B") {
		t.Fatalf("cleanup run = %+v", res)
	}

	// Consolidate job runs against the memory service.
	cons, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindConsolidate,
		Spec: &server.JobSpecView{Trigger: schedule.TriggerCron, Cron: "0 4 * * *"},
	})
	if err != nil {
		t.Fatalf("CreateJob consolidate: %v", err)
	}
	res, err = a.RunJob(ctx, cons.ID)
	if err != nil {
		t.Fatalf("RunJob consolidate: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "记忆巩固：") || !strings.Contains(res.Summary, "0 个对象") {
		t.Fatalf("consolidate run = %+v", res)
	}

	// Digest aggregates yesterday's usage and pushes it to the target.
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	yesterday := today.AddDate(0, 0, -1)
	if err := a.db.RecordUsage(ctx, usage.Record{
		SessionID: "s-usage", ChannelID: "qq-main", Provider: "fake", Model: "m",
		InputTokens: 100, OutputTokens: 20, CachedTokens: 5,
		CreatedAt: yesterday.Add(12 * time.Hour),
	}); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	digest, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindDigest,
		Spec: &server.JobSpecView{
			Trigger: schedule.TriggerInterval,
			Every:   "24h",
			Target:  &server.JobTargetView{ChannelID: "qq-main", Scope: "c2c", PeerID: "u1"},
		},
	})
	if err != nil {
		t.Fatalf("CreateJob digest: %v", err)
	}
	res, err = a.RunJob(ctx, digest.ID)
	if err != nil {
		t.Fatalf("RunJob digest: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "日报已发送") || !strings.Contains(res.Summary, "qq-main:c2c:u1") {
		t.Fatalf("digest run = %+v", res)
	}
	out := waitOutbound(t, env.adapter)
	for _, want := range []string{"【每日小结】" + yesterday.Format("2006-01-02"), "对话：1 轮（失败 0）", "输入 100 / 输出 20 / 缓存 5", "活跃会话："} {
		if !strings.Contains(out.Text, want) {
			t.Errorf("digest text missing %q: %q", want, out.Text)
		}
	}
	if out.Scope != channel.ScopeC2C || out.PeerID != "u1" || out.ReplyTo != nil {
		t.Fatalf("digest outbound = %+v", out)
	}

	// Validation and lookup errors map to AdminError statuses.
	_, err = a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindProactive,
		Spec: &server.JobSpecView{Trigger: schedule.TriggerInterval, Every: "1h"},
	})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.CreateJob(ctx, server.JobInput{Kind: "bogus", Spec: &server.JobSpecView{Trigger: schedule.TriggerInterval, Every: "1h"}})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindCleanup,
		Spec: &server.JobSpecView{Trigger: schedule.TriggerOnce, At: now.Add(-time.Hour).Format(time.RFC3339)},
	})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.CreateJob(ctx, server.JobInput{Kind: schedule.KindCleanup})
	requireAdminError(t, err, http.StatusBadRequest, "", "")

	_, err = a.RunJob(ctx, "missing")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	err = a.DeleteJob(ctx, "missing")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	disabled := false
	_, err = a.UpdateJob(ctx, "missing", server.JobInput{Enabled: &disabled})
	requireAdminError(t, err, http.StatusNotFound, "", "")

	// PATCH is partial: toggling enabled keeps kind and spec.
	upd, err := a.UpdateJob(ctx, clean.ID, server.JobInput{Enabled: &disabled})
	if err != nil {
		t.Fatalf("UpdateJob toggle: %v", err)
	}
	if upd.Enabled || upd.Kind != schedule.KindCleanup || upd.Spec.Trigger != schedule.TriggerInterval || upd.Spec.Every != "1h" || upd.NextRunAt != nil {
		t.Fatalf("toggled job = %+v", upd)
	}
	enabled := true
	_, err = a.UpdateJob(ctx, clean.ID, server.JobInput{
		Spec:    &server.JobSpecView{Trigger: schedule.TriggerInterval, Every: "0s"},
		Enabled: &enabled,
	})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	upd, err = a.UpdateJob(ctx, clean.ID, server.JobInput{
		Spec:    &server.JobSpecView{Trigger: schedule.TriggerCron, Cron: "30 3 * * *"},
		Enabled: &enabled,
	})
	if err != nil {
		t.Fatalf("UpdateJob spec: %v", err)
	}
	if !upd.Enabled || upd.Spec.Trigger != schedule.TriggerCron || upd.Spec.Cron != "30 3 * * *" || upd.NextRunAt == nil {
		t.Fatalf("updated job = %+v", upd)
	}

	jobs, err = a.ListJobs(ctx)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("jobs after create = %+v err=%v", jobs, err)
	}
	if err := a.DeleteJob(ctx, clean.ID); err != nil {
		t.Fatalf("DeleteJob: %v", err)
	}
	if _, err := a.scheduler.Get(ctx, clean.ID); err == nil {
		t.Fatal("deleted job still readable")
	}
}

func pipelineQuietConfig(idle, empty, maxWait, fragments int) pipeline.QuietWindowConfig {
	return pipeline.QuietWindowConfig{IdleMS: idle, EmptyShellMS: empty, MaxWaitMS: maxWait, MaxFragments: fragments}
}

func scheduleEnabledConfig(quietBlock string) func(string) string {
	return func(u string) string {
		base := baseConfigYAML(u)
		sched := "schedule:\n  enabled: true\n  threshold: 60\n  cooldown_minutes: 0\n  hourly_cap: 0\n  quiet_start: 0\n  quiet_end: 0\n  goodnight_minutes: 90\n"
		old := "rules:\n  quiet_window:\n    idle_ms: 0"
		return strings.Replace(base, old, sched+quietBlock, 1)
	}
}

func TestAppProactiveGateJobAndAntiDisturb(t *testing.T) {
	env := newTestEnv(t, scheduleEnabledConfig("rules:\n  quiet_window:\n    idle_ms: 0"))
	defer env.app.Close()
	a := env.app
	ctx := context.Background()

	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		proactive := false
		hasToolResult := false
		for _, m := range call.Messages {
			if m.Role == "system" && strings.Contains(m.text(), "[主动搭话]") {
				proactive = true
			}
			if m.Role == "tool" {
				hasToolResult = true
			}
		}
		if proactive && !hasToolResult {
			return fakeToolCall{Name: "qq_send", Args: `{"content":"想你了，在干嘛呀"}`}, true
		}
		return fakeToolCall{}, false
	}

	job, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindProactive,
		Spec: &server.JobSpecView{
			Trigger:  schedule.TriggerInterval,
			Every:    "1h",
			Target:   &server.JobTargetView{ChannelID: "qq-main", Scope: "c2c", PeerID: "u1"},
			Occasion: schedule.OccasionAppointment,
			Note:     "约好晚上一起看星星",
		},
	})
	if err != nil {
		t.Fatalf("CreateJob proactive: %v", err)
	}
	res, err := a.RunJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("RunJob proactive: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "主动搭话：已发送") || !strings.Contains(res.Summary, "约定 85分") {
		t.Fatalf("proactive run = %+v", res)
	}
	out := waitOutbound(t, env.adapter)
	if out.Text != "想你了，在干嘛呀" || out.Scope != channel.ScopeC2C || out.PeerID != "u1" || out.Kind != channel.OutKindText || out.ReplyTo != nil {
		t.Fatalf("proactive outbound = %+v", out)
	}

	// The delivered proactive message is persisted as an assistant row only.
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	sess, err := a.sessions.Get(ctx, key)
	if err != nil {
		t.Fatalf("session after proactive: %v", err)
	}
	msgs, err := a.db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Role != "assistant" || msgs[0].Content != "想你了，在干嘛呀" || msgs[0].SenderName != "peanuts" {
		t.Fatalf("proactive transcript = %+v err=%v", msgs, err)
	}

	// Only qq_send was exposed and the proactive hint reached the system prompt.
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	for i, call := range calls {
		tools := string(call.Tools)
		if !strings.Contains(tools, "qq_send") || strings.Contains(tools, "memory_search") || strings.Contains(tools, "recall") {
			t.Errorf("call %d tools = %s", i, tools)
		}
	}
	sys := calls[0].Messages[0].text()
	if !strings.Contains(sys, "[主动搭话]") || !strings.Contains(sys, "约好晚上一起看星星") || !strings.Contains(sys, "约定（85 分）") {
		t.Fatalf("system prompt = %q", sys)
	}
	last := calls[1].Messages[len(calls[1].Messages)-1]
	if last.Role != "tool" || last.text() != "已发送" {
		t.Fatalf("tool result message = %+v", last)
	}

	ref := schedule.Ref{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	st, err := a.db.GetPeerState(ctx, ref)
	if err != nil || st.LastBotAt.IsZero() || st.LastProactiveAt.IsZero() {
		t.Fatalf("peer state after proactive = %+v err=%v", st, err)
	}
	if n, err := a.db.CountProactiveSince(ctx, ref, time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("proactive count = %d err=%v", n, err)
	}

	// Saying goodnight blocks proactive messages for the configured window
	// without even asking the model.
	if err := a.Deliver(ctx, "qq-main", channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindText, Text: "晚安，明天见",
	}); err != nil {
		t.Fatalf("Deliver goodnight: %v", err)
	}
	if out := waitOutbound(t, env.adapter); out.Text != "晚安，明天见" {
		t.Fatalf("goodnight outbound = %+v", out)
	}
	st, _ = a.db.GetPeerState(ctx, ref)
	if st.LastGoodnightAt.IsZero() {
		t.Fatalf("goodnight not recorded: %+v", st)
	}
	beforeCalls := len(env.llm.callsCopy())
	res, err = a.RunJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("RunJob after goodnight: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "主动搭话：跳过（刚说过晚安）") {
		t.Fatalf("goodnight run = %+v", res)
	}
	expectNoOutbound(t, env.adapter, 80*time.Millisecond)
	if len(env.llm.callsCopy()) != beforeCalls {
		t.Fatalf("model was asked despite goodnight window")
	}
	if n, _ := a.db.CountProactiveSince(ctx, ref, time.Now().Add(-time.Hour)); n != 1 {
		t.Fatalf("skipped attempt recorded in proactive log: %d", n)
	}

	// Model silence: a plain-text answer sends nothing and records spoke=0.
	env.llm.mu.Lock()
	env.llm.toolHook = nil
	env.llm.mu.Unlock()
	job2, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindProactive,
		Spec: &server.JobSpecView{
			Trigger:  schedule.TriggerInterval,
			Every:    "1h",
			Target:   &server.JobTargetView{ChannelID: "qq-main", Scope: "c2c", PeerID: "u2"},
			Occasion: schedule.OccasionAppointment,
			Note:     "午安提醒",
		},
	})
	if err != nil {
		t.Fatalf("CreateJob proactive u2: %v", err)
	}
	res, err = a.RunJob(ctx, job2.ID)
	if err != nil {
		t.Fatalf("RunJob proactive u2: %v", err)
	}
	if res.Error != "" || !strings.Contains(res.Summary, "主动搭话：模型选择沉默") {
		t.Fatalf("silent run = %+v", res)
	}
	expectNoOutbound(t, env.adapter, 80*time.Millisecond)
	ref2 := schedule.Ref{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u2"}
	st2, _ := a.db.GetPeerState(ctx, ref2)
	if st2.LastProactiveAt.IsZero() {
		t.Fatalf("silent attempt not recorded in peer state: %+v", st2)
	}
	if n, _ := a.db.CountProactiveSince(ctx, ref2, time.Now().Add(-time.Hour)); n != 0 {
		t.Fatalf("silent attempt counted as spoke: %d", n)
	}
	u2Key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u2"}
	s2, err := a.sessions.Get(ctx, u2Key)
	if err != nil {
		t.Fatalf("u2 session: %v", err)
	}
	if msgs, _ := a.db.RecentMessages(ctx, s2.ID, s2.Epoch, 10); len(msgs) != 0 {
		t.Fatalf("silent proactive turn persisted %+v", msgs)
	}
	lastCall := env.llm.callsCopy()
	sysLast := lastCall[len(lastCall)-1].Messages[0].text()
	if !strings.Contains(sysLast, "[主动搭话]") || !strings.Contains(sysLast, "午安提醒") {
		t.Fatalf("u2 system prompt = %q", sysLast)
	}
}

func TestAppGroupSilentRhythmAndQuietConfig(t *testing.T) {
	quietBlock := "rules:\n  quiet_window:\n    idle_ms: 100\n    empty_shell_ms: 200\n    max_wait_ms: 1000\n    max_fragments: 4"
	env := newTestEnv(t, scheduleEnabledConfig(quietBlock))
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	a := env.app
	ctx := context.Background()

	// Baseline rhythm: config values pass through unchanged.
	base := a.quietConfigFor("qq-main:group:g1")
	if base != (pipelineQuietConfig(100, 200, 1000, 4)) {
		t.Fatalf("baseline quiet config = %+v", base)
	}
	if c2c := a.quietConfigFor("qq-main:c2c:u1"); c2c != base {
		t.Fatalf("c2c quiet config = %+v", c2c)
	}

	// /quiet doubles the windows.
	env.adapter.events <- groupEvent("q1", "g1", "owner-1", "主人", "/quiet", true, "mq1")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "已切换群节奏为：安静") {
		t.Fatalf("/quiet reply = %+v", out)
	}
	gref := schedule.Ref{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	waitFor(t, 2*time.Second, "bot activity after /quiet reply", func() bool {
		st, err := a.db.GetPeerState(ctx, gref)
		return err == nil && !st.LastBotAt.IsZero()
	})
	st, err := a.db.GetPeerState(ctx, gref)
	if err != nil || st.Rhythm != schedule.RhythmQuiet || st.LastUserAt.IsZero() || st.LastBotAt.IsZero() {
		t.Fatalf("state after /quiet = %+v err=%v", st, err)
	}
	if got := a.quietConfigFor("qq-main:group:g1"); got != (pipelineQuietConfig(200, 400, 2000, 4)) {
		t.Fatalf("quiet config = %+v", got)
	}
	// A quiet group is skipped by proactive jobs.
	job, err := a.CreateJob(ctx, server.JobInput{
		Kind: schedule.KindProactive,
		Spec: &server.JobSpecView{
			Trigger:  schedule.TriggerInterval,
			Every:    "1h",
			Target:   &server.JobTargetView{ChannelID: "qq-main", Scope: "group", PeerID: "g1"},
			Occasion: schedule.OccasionAppointment,
			Note:     "群里聊聊",
		},
	})
	if err != nil {
		t.Fatalf("CreateJob group proactive: %v", err)
	}
	res, err := a.RunJob(ctx, job.ID)
	if err != nil || res.Error != "" || !strings.Contains(res.Summary, "主动搭话：跳过（群节奏为安静）") {
		t.Fatalf("quiet rhythm run = %+v err=%v", res, err)
	}

	// /chatty halves the windows and /normal restores the baseline.
	env.adapter.events <- groupEvent("q2", "g1", "owner-1", "主人", "/chatty", true, "mq2")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "已切换群节奏为：活跃") {
		t.Fatalf("/chatty reply = %+v", out)
	}
	if got := a.quietConfigFor("qq-main:group:g1"); got != (pipelineQuietConfig(50, 100, 500, 4)) {
		t.Fatalf("chatty config = %+v", got)
	}
	env.adapter.events <- groupEvent("q3", "g1", "owner-1", "主人", "/normal", true, "mq3")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "已切换群节奏为：正常") {
		t.Fatalf("/normal reply = %+v", out)
	}
	if got := a.quietConfigFor("qq-main:group:g1"); got != base {
		t.Fatalf("normal config = %+v", got)
	}

	// Members cannot change group state.
	env.adapter.events <- groupEvent("s0", "g1", "member-1", "群友", "/silent 5", true, "ms0")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "权限不足") {
		t.Fatalf("member /silent reply = %+v", out)
	}
	if a.groupSilent("qq-main", "g1") {
		t.Fatal("member changed silent state")
	}

	// Owner mutes the group; messages are dropped at wake while commands still work.
	env.adapter.events <- groupEvent("s1", "g1", "owner-1", "主人", "/silent 5", true, "ms1")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "已开启群静音 5 分钟") {
		t.Fatalf("owner /silent reply = %+v", out)
	}
	if !a.groupSilent("qq-main", "g1") || a.groupSilent("qq-main", "g2") {
		t.Fatalf("groupSilent g1=%v g2=%v", a.groupSilent("qq-main", "g1"), a.groupSilent("qq-main", "g2"))
	}
	beforeLLM := len(env.llm.callsCopy())
	env.adapter.events <- groupEvent("s2", "g1", "member-1", "群友", "在吗", true, "ms2")
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if len(env.llm.callsCopy()) != beforeLLM {
		t.Fatal("silent group triggered the model")
	}
	// The dropped message still lands in history as role=context.
	gkey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	gsess, err := a.sessions.Get(ctx, gkey)
	if err != nil {
		t.Fatalf("group session: %v", err)
	}
	gmsgs, _ := a.db.RecentMessages(ctx, gsess.ID, gsess.Epoch, 10)
	if len(gmsgs) != 1 || gmsgs[0].Role != "context" || gmsgs[0].Content != "在吗" {
		t.Fatalf("silent group transcript = %+v", gmsgs)
	}
	st, _ = a.db.GetPeerState(ctx, gref)
	if st.LastUserAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("untriggered group message did not mark user active: %+v", st)
	}

	// Slash commands short-circuit before wake and still reply while muted.
	env.adapter.events <- groupEvent("s3", "g1", "owner-1", "主人", "/ping", true, "ms3")
	if out := waitOutbound(t, env.adapter); !strings.HasPrefix(out.Text, "pong") {
		t.Fatalf("/ping reply while muted = %+v", out)
	}
	// Proactive jobs skip muted groups.
	res, err = a.RunJob(ctx, job.ID)
	if err != nil || res.Error != "" || !strings.Contains(res.Summary, "主动搭话：跳过（群静音中）") {
		t.Fatalf("silent group run = %+v err=%v", res, err)
	}

	// Lifting the mute restores wake.
	env.adapter.events <- groupEvent("s4", "g1", "owner-1", "主人", "/silent", true, "ms4")
	if out := waitOutbound(t, env.adapter); !strings.Contains(out.Text, "已解除群静音") {
		t.Fatalf("lift /silent reply = %+v", out)
	}
	if a.groupSilent("qq-main", "g1") {
		t.Fatal("mute not lifted")
	}
	env.adapter.events <- groupEvent("s5", "g1", "member-1", "群友", "再聊", true, "ms5")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:再聊" {
		t.Fatalf("reply after unmute = %+v", out)
	}
}

func TestQuietConfigScalingAndGoodnight(t *testing.T) {
	cfg := pipelineQuietConfig(100, 201, 1000, 4)
	if got := scaleQuietConfig(cfg, schedule.RhythmQuiet); got != (pipelineQuietConfig(200, 402, 2000, 4)) {
		t.Fatalf("quiet scale = %+v", got)
	}
	if got := scaleQuietConfig(cfg, schedule.RhythmChatty); got != (pipelineQuietConfig(50, 100, 500, 4)) {
		t.Fatalf("chatty scale = %+v", got)
	}
	if got := scaleQuietConfig(cfg, schedule.RhythmNormal); got != cfg {
		t.Fatalf("normal scale = %+v", got)
	}
	small := pipelineQuietConfig(1, 3, 0, 4)
	if got := scaleQuietConfig(small, schedule.RhythmChatty); got.IdleMS != 1 || got.EmptyShellMS != 1 || got.MaxWaitMS != 0 {
		t.Fatalf("chatty minimum clamp = %+v", got)
	}

	for text, want := range map[string]bool{
		"晚安":             true,
		"晚安，明天见":         true,
		"我要睡觉了":          true,
		"Good night!":    true,
		"goodnight~":     true,
		"好梦":             true,
		"你好":             false,
		"":               false,
		"今天晚安了吗":         true,
		"not a greeting": false,
	} {
		if got := isGoodnightText(text); got != want {
			t.Errorf("isGoodnightText(%q) = %v, want %v", text, got, want)
		}
	}
}
