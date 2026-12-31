package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/pipeline"
	"peanuts/internal/schedule"
	"peanuts/internal/session"
	"peanuts/internal/usage"
)

func (a *App) proactiveSettings() schedule.ProactiveSettings {
	sc := a.cfgMgr.Current().Config().Schedule
	return schedule.ProactiveSettings{
		Enabled:    sc.Enabled,
		Threshold:  sc.Threshold,
		Cooldown:   time.Duration(sc.CooldownMinutes) * time.Minute,
		HourlyCap:  sc.HourlyCap,
		QuietStart: sc.QuietStart,
		QuietEnd:   sc.QuietEnd,
		Goodnight:  time.Duration(sc.GoodnightMinutes) * time.Minute,
	}
}

// Gate implements schedule.Speaker: it asks the model whether to speak on a
// proactive opportunity; the model stays silent or calls qq_send.
func (a *App) Gate(ctx context.Context, target schedule.Ref, opp schedule.Opportunity, state schedule.PeerState, job schedule.Job) (bool, string, error) {
	cr := a.channelByID(target.ChannelID)
	if cr == nil {
		return false, "通道未运行", nil
	}
	if a.sessions == nil || a.runtime == nil {
		return false, "会话服务不可用", nil
	}
	key := session.Key{ChannelID: target.ChannelID, Scope: target.Scope, PeerID: target.PeerID}
	sess, err := a.sessions.GetOrCreate(ctx, key)
	if err != nil {
		return false, "", err
	}
	if a.runtime.Busy(sess.ID) || a.sessions.QueueStatus(sess.ID).Busy() {
		return false, "会话正忙", nil
	}
	hint := proactiveHint(opp, time.Now())
	var (
		spoke  bool
		runErr error
	)
	submitErr := a.sessions.SubmitWait(ctx, sess.ID, func(jobCtx context.Context) error {
		cur, gerr := a.sessions.GetByID(jobCtx, sess.ID)
		if gerr != nil {
			runErr = gerr
			return nil
		}
		res, rerr := a.runtime.Run(jobCtx, agent.RunRequest{
			Session:       cur,
			SenderID:      "system",
			SenderName:    "peanuts",
			Tier:          auth.TierOwner,
			Text:          "请根据当前机会决定是否主动说点什么。",
			Proactive:     true,
			ProactiveHint: hint,
		}, nil)
		runErr = rerr
		for _, text := range res.Delivered {
			if strings.TrimSpace(text) == "" {
				continue
			}
			spoke = true
			if _, perr := a.db.AppendMessage(jobCtx, session.Message{
				ChannelID:  target.ChannelID,
				SessionID:  cur.ID,
				Epoch:      cur.Epoch,
				Role:       "assistant",
				SenderID:   "assistant",
				SenderName: "peanuts",
				Content:    text,
			}); perr != nil && a.log != nil {
				a.log.Warn("persist proactive message failed", "session", cur.ID, "err", perr)
			}
		}
		if spoke && a.memoryMgr != nil {
			a.memoryMgr.EnqueueBackfill(cur.ID)
		}
		return nil
	})
	if submitErr != nil {
		if errors.Is(submitErr, session.ErrQueueFull) {
			return false, "会话正忙", nil
		}
		return false, "", submitErr
	}
	if runErr != nil {
		if spoke {
			return true, "已发送（后续处理出错）", runErr
		}
		return false, "", runErr
	}
	if spoke {
		return true, "已发送", nil
	}
	return false, "模型选择沉默", nil
}

func proactiveHint(opp schedule.Opportunity, now time.Time) string {
	lines := []string{
		fmt.Sprintf("机会类型：%s（%d 分）", opp.Label(), opp.Score),
		"判定原因：" + opp.Reason,
	}
	if note := strings.TrimSpace(opp.Note); note != "" {
		lines = append(lines, "约定内容："+note)
	}
	lines = append(lines, "当前时间："+now.Format("2006-01-02 15:04"))
	lines = append(lines, "请结合上下文和记忆，决定要不要主动开口：想打扰就用 qq_send 发一条简短自然的消息；不想打扰就保持沉默。")
	return strings.Join(lines, "\n")
}

// SetSilentUntil implements command.GroupState (/silent).
func (a *App) SetSilentUntil(ctx context.Context, channelID string, scope channel.Scope, peerID string, until time.Time) error {
	if a.db == nil {
		return errors.New("存储服务不可用")
	}
	return a.db.SetSilentUntil(ctx, schedule.Ref{ChannelID: channelID, Scope: scope, PeerID: peerID}, until)
}

// SetRhythm implements command.GroupState (/quiet /normal /chatty).
func (a *App) SetRhythm(ctx context.Context, channelID string, scope channel.Scope, peerID, rhythm string) error {
	if a.db == nil {
		return errors.New("存储服务不可用")
	}
	return a.db.SetRhythm(ctx, schedule.Ref{ChannelID: channelID, Scope: scope, PeerID: peerID}, rhythm)
}

func (a *App) runConsolidateJob(ctx context.Context, _ schedule.Job, _ schedule.JobSpec) (string, error) {
	if a.memoryMgr == nil {
		return "", errors.New("记忆服务不可用")
	}
	res, err := a.memoryMgr.Consolidate(ctx, "")
	if err != nil {
		if errors.Is(err, memory.ErrDisabled) {
			return "记忆巩固：记忆功能未开启", nil
		}
		return "", err
	}
	return fmt.Sprintf("记忆巩固：%s，处理 %d 个对象，生成 %d 篇日记，%d 条关系", res.Day, res.Peers, res.Diaries, res.Edges), nil
}

func (a *App) runCleanupJob(ctx context.Context, _ schedule.Job, _ schedule.JobSpec) (string, error) {
	if a.mediaMgr == nil {
		return "", errors.New("媒体服务不可用")
	}
	res, err := a.mediaMgr.CleanupDetails(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("清理过期媒体：删除 %d 个文件，释放 %s", res.Removed, formatBytes(res.FreedBytes)), nil
}

func (a *App) runDigestJob(ctx context.Context, _ schedule.Job, spec schedule.JobSpec) (string, error) {
	target := spec.Target.Ref()
	if !target.Valid() {
		return "", errors.New("日报目标会话无效")
	}
	if a.channelByID(target.ChannelID) == nil {
		return "", fmt.Errorf("通道 %s 未运行", target.ChannelID)
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	from := today.AddDate(0, 0, -1)

	lines := []string{"【每日小结】" + from.Format("2006-01-02")}
	var sum usage.DailyStat
	stats, err := a.db.UsageDaily(ctx, from.Unix(), today.Unix())
	if err != nil {
		return "", fmt.Errorf("查询昨日用量失败: %w", err)
	}
	for _, s := range stats {
		sum.Turns += s.Turns
		sum.Errors += s.Errors
		sum.InputTokens += s.InputTokens
		sum.OutputTokens += s.OutputTokens
		sum.CachedTokens += s.CachedTokens
	}
	if sum.Turns == 0 {
		lines = append(lines, "对话：昨日暂无对话记录")
	} else {
		lines = append(lines, fmt.Sprintf("对话：%d 轮（失败 %d）", sum.Turns, sum.Errors))
		lines = append(lines, fmt.Sprintf("Token：输入 %d / 输出 %d / 缓存 %d", sum.InputTokens, sum.OutputTokens, sum.CachedTokens))
	}
	if sessions, lerr := a.db.ListSessions(ctx); lerr == nil {
		active := 0
		for _, s := range sessions {
			if !s.UpdatedAt.Before(from) && s.UpdatedAt.Before(today) {
				active++
			}
		}
		lines = append(lines, fmt.Sprintf("活跃会话：%d 个", active))
	}
	text := strings.Join(lines, "\n")
	if err := a.Deliver(ctx, target.ChannelID, channel.Outbound{
		Scope:  target.Scope,
		PeerID: target.PeerID,
		Kind:   channel.OutKindText,
		Text:   text,
	}); err != nil {
		return "", fmt.Errorf("发送日报失败: %w", err)
	}
	return "日报已发送（" + target.SessionKey() + "）", nil
}

func (a *App) quietConfigFor(sessionKey string) pipeline.QuietWindowConfig {
	ref, err := schedule.ParseSessionKey(sessionKey)
	channelID := ""
	if err == nil {
		channelID = ref.ChannelID
	}
	qw := a.channelRules(channelID).QuietWindow
	cfg := pipeline.QuietWindowConfig{
		IdleMS:       qw.IdleMS,
		EmptyShellMS: qw.EmptyShellMS,
		MaxWaitMS:    qw.MaxWaitMS,
		MaxFragments: qw.MaxFragments,
	}
	if err != nil || ref.Scope != channel.ScopeGroup || a.db == nil {
		return cfg
	}
	ctx, cancel := a.shortCtx()
	defer cancel()
	st, err := a.db.GetPeerState(ctx, ref)
	if err != nil {
		return cfg
	}
	return scaleQuietConfig(cfg, st.Rhythm)
}

func scaleQuietConfig(cfg pipeline.QuietWindowConfig, rhythm string) pipeline.QuietWindowConfig {
	switch rhythm {
	case schedule.RhythmQuiet:
		cfg.IdleMS *= 2
		cfg.EmptyShellMS *= 2
		cfg.MaxWaitMS *= 2
	case schedule.RhythmChatty:
		cfg.IdleMS = halfMS(cfg.IdleMS)
		cfg.EmptyShellMS = halfMS(cfg.EmptyShellMS)
		cfg.MaxWaitMS = halfMS(cfg.MaxWaitMS)
	}
	return cfg
}

func halfMS(v int) int {
	if v <= 0 {
		return v
	}
	if n := v / 2; n >= 1 {
		return n
	}
	return 1
}

func (a *App) groupSilent(channelID, peerID string) bool {
	if a.db == nil {
		return false
	}
	ctx, cancel := a.shortCtx()
	defer cancel()
	st, err := a.db.GetPeerState(ctx, schedule.Ref{ChannelID: channelID, Scope: channel.ScopeGroup, PeerID: peerID})
	if err != nil {
		if a.log != nil {
			a.log.Debug("group silent lookup failed", "channel", channelID, "peer", peerID, "err", err)
		}
		return false
	}
	return schedule.IsSilent(st, time.Now())
}

func (a *App) shortCtx() (context.Context, context.CancelFunc) {
	parent := a.baseCtx
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, 2*time.Second)
}

func (a *App) markUserActive(ctx context.Context, channelID string, scope channel.Scope, peerID string, at time.Time) {
	if a.db == nil {
		return
	}
	ref := schedule.Ref{ChannelID: channelID, Scope: scope, PeerID: peerID}
	if !ref.Valid() {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if err := a.db.MarkUserActive(ctx, ref, at); err != nil && a.log != nil {
		a.log.Debug("mark user active failed", "peer", ref.SessionKey(), "err", err)
	}
}

func (a *App) markBotActive(ctx context.Context, channelID string, scope channel.Scope, peerID, text string) {
	if a.db == nil {
		return
	}
	ref := schedule.Ref{ChannelID: channelID, Scope: scope, PeerID: peerID}
	if !ref.Valid() {
		return
	}
	if err := a.db.MarkBotActive(ctx, ref, time.Now(), isGoodnightText(text)); err != nil && a.log != nil {
		a.log.Debug("mark bot active failed", "peer", ref.SessionKey(), "err", err)
	}
}

func isGoodnightText(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	for _, kw := range []string{"晚安", "好梦", "睡了", "睡觉", "去睡", "goodnight", "good night"} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	for _, unit := range []string{"KB", "MB", "GB", "TB"} {
		v /= 1024
		if v < 1024 || unit == "TB" {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return fmt.Sprintf("%d B", n)
}
