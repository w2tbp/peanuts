package command

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/schedule"
	"peanuts/internal/session"
)

func keyOf(req Request) session.Key {
	return session.Key{ChannelID: req.ChannelID, Scope: req.Scope, PeerID: req.PeerID}
}

// RegisterBuiltins registers the built-in command set: /new (/reset /clear),
// /compact, /stop, /model, /preset, /status (/bot-status), /forget, /silent,
// /quiet /normal /chatty, /ping, /help.
func RegisterBuiltins(r *Router) {
	r.Register(Spec{
		Name:    "new",
		Aliases: []string{"reset", "clear"},
		MinTier: auth.TierMember,
		Usage:   "/new（/reset /clear）",
		Desc:    "开始新对话，之前的消息不再进入上下文",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			key := keyOf(req)
			s, err := r.opts.Sessions.ResetEpoch(ctx, key)
			if err != nil {
				return "", err
			}
			if r.opts.OnNewSession != nil {
				r.opts.OnNewSession(key)
			}
			return fmt.Sprintf("已开始新对话（epoch %d），之前的消息不再作为上下文。", s.Epoch), nil
		},
	})

	r.Register(Spec{
		Name:    "compact",
		MinTier: auth.TierMember,
		Usage:   "/compact",
		Desc:    "压缩当前会话历史（旧对话替换为摘要，并开启新会话）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			if r.opts.Runtime == nil {
				return "运行时不可用，无法压缩。", nil
			}
			s, err := r.opts.Sessions.GetOrCreate(ctx, keyOf(req))
			if err != nil {
				return "", err
			}
			if r.opts.Runtime.Busy(s.ID) {
				return "正在生成中，无法压缩。", nil
			}
			n, err := r.opts.Runtime.Compact(ctx, s)
			if err != nil {
				return "", err
			}
			if n == 0 {
				return "没有可压缩的历史（当前历史条数未超过保留阈值）。", nil
			}
			return fmt.Sprintf("已压缩 %d 条历史记录，并开启新会话。", n), nil
		},
	})

	r.Register(Spec{
		Name:    "stop",
		MinTier: auth.TierMember,
		Usage:   "/stop",
		Desc:    "中止当前正在生成的回复",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			if r.opts.Runtime == nil {
				return "运行时不可用，无法停止。", nil
			}
			s, err := r.opts.Sessions.GetOrCreate(ctx, keyOf(req))
			if err != nil {
				return "", err
			}
			if r.opts.Runtime.Stop(s.ID) {
				return "已停止当前生成。", nil
			}
			return "当前没有正在生成的回复。", nil
		},
	})

	r.Register(Spec{
		Name:    "model",
		MinTier: auth.TierMember,
		Usage:   "/model [名称]",
		Desc:    "查看或切换当前会话模型（切换仅主人可用）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			s, err := r.opts.Sessions.GetOrCreate(ctx, keyOf(req))
			if err != nil {
				return "", err
			}
			defaultModel := ""
			if r.opts.Models != nil {
				defaultModel = r.opts.Models.DefaultModel()
			}
			if len(args) == 0 {
				cur, src := s.Model, "会话覆盖"
				if cur == "" {
					cur, src = defaultModel, "默认"
				}
				if cur == "" {
					cur = "（未配置）"
				}
				var b strings.Builder
				fmt.Fprintf(&b, "当前模型：%s（%s）", cur, src)
				if list := r.availableModels(); len(list) > 0 {
					fmt.Fprintf(&b, "\n可用模型：%s", strings.Join(list, ", "))
				}
				if req.Tier < auth.TierOwner {
					b.WriteString("\n提示：切换模型仅主人可用。")
				}
				return b.String(), nil
			}
			if req.Tier < auth.TierOwner {
				return "权限不足：仅主人可切换模型。", nil
			}
			name := strings.TrimSpace(args[0])
			if name == "default" || name == "reset" {
				if _, err := r.opts.Sessions.SetModel(ctx, keyOf(req), ""); err != nil {
					return "", err
				}
				if defaultModel == "" {
					return "已恢复默认模型。", nil
				}
				return fmt.Sprintf("已恢复默认模型（%s）。", defaultModel), nil
			}
			if list := r.availableModels(); len(list) > 0 {
				found := false
				for _, m := range list {
					if m == name {
						found = true
						break
					}
				}
				if !found {
					return fmt.Sprintf("未知模型：%s\n可用模型：%s", name, strings.Join(list, ", ")), nil
				}
			}
			if _, err := r.opts.Sessions.SetModel(ctx, keyOf(req), name); err != nil {
				return "", err
			}
			return fmt.Sprintf("已切换当前会话模型为 %s（仅本会话生效）。", name), nil
		},
	})

	r.Register(Spec{
		Name:    "preset",
		MinTier: auth.TierMember,
		Usage:   "/preset [名称]",
		Desc:    "查看或切换当前会话预设（切换仅主人可用）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			s, err := r.opts.Sessions.GetOrCreate(ctx, keyOf(req))
			if err != nil {
				return "", err
			}
			if r.opts.Presets == nil {
				return "当前部署未配置预设。", nil
			}
			list := r.opts.Presets.Presets()
			def := r.opts.Presets.DefaultPreset()
			if len(args) == 0 {
				cur, src := s.Preset, "会话覆盖"
				if cur == "" {
					cur, src = def, "默认"
				}
				if cur == "" {
					cur, src = "（无）", "默认"
				}
				var b strings.Builder
				fmt.Fprintf(&b, "当前预设：%s（%s）", cur, src)
				if len(list) == 0 {
					b.WriteString("\n当前部署未配置预设。")
				} else {
					b.WriteString("\n可用预设：")
					for _, p := range list {
						b.WriteString("\n- " + p.Name)
						if p.Name == def {
							b.WriteString("（默认）")
						}
						if p.Description != "" {
							b.WriteString(" — " + p.Description)
						}
					}
				}
				if req.Tier < auth.TierOwner {
					b.WriteString("\n提示：切换预设仅主人可用。")
				}
				return b.String(), nil
			}
			if req.Tier < auth.TierOwner {
				return "权限不足：仅主人可切换预设。", nil
			}
			name := strings.TrimSpace(args[0])
			if name == "reset" || name == "default" {
				if _, err := r.opts.Sessions.SetPreset(ctx, keyOf(req), ""); err != nil {
					return "", err
				}
				if def != "" {
					return fmt.Sprintf("已恢复默认预设（%s）。", def), nil
				}
				return "已恢复默认预设。", nil
			}
			found := false
			names := make([]string, 0, len(list))
			for _, p := range list {
				names = append(names, p.Name)
				if p.Name == name {
					found = true
				}
			}
			if !found {
				if len(names) == 0 {
					return fmt.Sprintf("未知预设：%s（当前部署未配置预设）", name), nil
				}
				return fmt.Sprintf("未知预设：%s\n可用预设：%s", name, strings.Join(names, ", ")), nil
			}
			if _, err := r.opts.Sessions.SetPreset(ctx, keyOf(req), name); err != nil {
				return "", err
			}
			return fmt.Sprintf("已切换当前会话预设为 %s（仅本会话生效，下一轮对话开始应用）。", name), nil
		},
	})

	r.Register(Spec{
		Name:    "status",
		Aliases: []string{"bot-status"},
		MinTier: auth.TierMember,
		Usage:   "/status（/bot-status）",
		Desc:    "查看当前会话状态（模型、预设、用量、上下文、运行状态）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			s, err := r.opts.Sessions.GetOrCreate(ctx, keyOf(req))
			if err != nil {
				return "", err
			}
			defaultModel := ""
			if r.opts.Models != nil {
				defaultModel = r.opts.Models.DefaultModel()
			}
			model, src := s.Model, "会话覆盖"
			if model == "" {
				model, src = defaultModel, "默认"
			}
			if model == "" {
				model, src = "未配置", "默认"
			}
			runState := "空闲"
			if r.opts.Runtime != nil && r.opts.Runtime.Busy(s.ID) {
				runState = "生成中"
			}
			lines := []string{
				"会话状态",
				fmt.Sprintf("会话：%s（epoch %d）", s.ID, s.Epoch),
				fmt.Sprintf("模型：%s（%s）", model, src),
			}
			if r.opts.Presets != nil {
				cur, psrc := s.Preset, "会话覆盖"
				if cur == "" {
					cur, psrc = r.opts.Presets.DefaultPreset(), "默认"
				}
				if cur == "" {
					cur, psrc = "（无）", "默认"
				}
				lines = append(lines, fmt.Sprintf("预设：%s（%s）", cur, psrc))
			}
			lines = append(lines, "运行："+runState)
			if r.opts.Usage != nil {
				t, uerr := r.opts.Usage.SessionTotals(ctx, s.ID)
				if uerr != nil {
					r.opts.Logger.Warn("usage totals failed", "session", s.ID, "err", uerr)
					lines = append(lines, "用量：查询失败")
				} else {
					lines = append(lines, fmt.Sprintf("用量：累计输入 %d / 输出 %d / 缓存 %d tokens（%d 轮）", t.InputTokens, t.OutputTokens, t.CachedTokens, t.Turns))
				}
			}
			if r.opts.Runtime != nil {
				used, limit := r.opts.Runtime.ContextUsage(ctx, s)
				if limit > 0 {
					pct := float64(used) * 100 / float64(limit)
					lines = append(lines, fmt.Sprintf("上下文：约 %d / %d tokens（%.1f%%）", used, limit, pct))
				}
			}
			lines = append(lines, "身份："+req.Tier.String())
			return strings.Join(lines, "\n"), nil
		},
	})

	r.Register(Spec{
		Name:    "forget",
		MinTier: auth.TierMember,
		Usage:   "/forget [break|archive|delete]",
		Desc:    "遗忘当前会话对象的记忆（默认断链；delete 需二次确认）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			if req.Scope == channel.ScopeGroup && req.Tier < auth.TierAdmin {
				return "权限不足：群聊中只有管理员或主人可以使用 /forget。", nil
			}
			mode := "break"
			if len(args) > 0 {
				switch strings.ToLower(strings.TrimSpace(args[0])) {
				case "break", "archive", "delete":
					mode = strings.ToLower(strings.TrimSpace(args[0]))
				default:
					return forgetUsage, nil
				}
			}
			confirm := false
			if len(args) > 1 {
				if mode == "delete" && len(args) == 2 && strings.EqualFold(strings.TrimSpace(args[1]), "confirm") {
					confirm = true
				} else {
					return forgetUsage, nil
				}
			}
			if strings.TrimSpace(req.PeerID) == "" {
				return "无法确定当前会话对象，不能遗忘记忆。", nil
			}
			if r.opts.Forget == nil {
				return "记忆功能不可用，无法遗忘。", nil
			}
			if mode == "delete" && !confirm {
				return "危险操作：将彻底删除当前会话对象的全部记忆，且不可恢复。\n如确认，请再次发送：/forget delete confirm", nil
			}
			res, err := r.opts.Forget.ForgetPeer(ctx, req.ChannelID, req.Scope, req.PeerID, mode)
			if err != nil {
				return "", err
			}
			total := res.Total()
			switch mode {
			case "break":
				return fmt.Sprintf("已断链：与当前会话对象相关的记忆不再被提起（数据保留，可恢复）。共处理 %d 条。", total), nil
			case "archive":
				return fmt.Sprintf("已归档：与当前会话对象相关的记忆快照已保留，不再参与召回。共处理 %d 条。", total), nil
			default:
				return fmt.Sprintf("已彻底删除当前会话对象的相关记忆，共 %d 条。", total), nil
			}
		},
	})

	r.Register(Spec{
		Name:    "silent",
		MinTier: auth.TierAdmin,
		Usage:   "/silent [分钟]",
		Desc:    "群静音 N 分钟（上限 7 天；不带参数或 0 解除）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			if req.Scope != channel.ScopeGroup {
				return "该命令仅在群聊中可用。", nil
			}
			if r.opts.Groups == nil {
				return "群状态服务不可用。", nil
			}
			if len(args) > 0 {
				n, err := strconv.Atoi(strings.TrimSpace(args[0]))
				if err != nil || n < 0 {
					return silentUsage, nil
				}
				if n == 0 {
					args = nil
				} else {
					if n > maxSilentMinutes {
						return fmt.Sprintf("静音时长最多 7 天（%d 分钟）。", maxSilentMinutes), nil
					}
					until := r.opts.Now().Add(time.Duration(n) * time.Minute)
					if err := r.opts.Groups.SetSilentUntil(ctx, req.ChannelID, req.Scope, req.PeerID, until); err != nil {
						return "", err
					}
					return fmt.Sprintf("已开启群静音 %d 分钟，至 %s（期间不触发对话，斜杠命令仍可用）。",
						n, until.Format("2006-01-02 15:04")), nil
				}
			}
			if err := r.opts.Groups.SetSilentUntil(ctx, req.ChannelID, req.Scope, req.PeerID, time.Time{}); err != nil {
				return "", err
			}
			return "已解除群静音，恢复正常唤醒。", nil
		},
	})

	for _, gear := range []struct {
		name   string
		rhythm string
		desc   string
		reply  string
	}{
		{schedule.RhythmQuiet, schedule.RhythmQuiet, "群节奏设为安静（攒批更慢，不主动搭话）", "已切换群节奏为：安静（消息攒批更慢，不主动搭话）。"},
		{schedule.RhythmNormal, schedule.RhythmNormal, "群节奏设为正常（默认）", "已切换群节奏为：正常。"},
		{schedule.RhythmChatty, schedule.RhythmChatty, "群节奏设为活跃（攒批更快，回复更积极）", "已切换群节奏为：活跃（消息攒批更快，回复更积极）。"},
	} {
		r.Register(Spec{
			Name:    gear.name,
			MinTier: auth.TierAdmin,
			Usage:   "/" + gear.name,
			Desc:    gear.desc,
			Run: func(ctx context.Context, req Request, args []string) (string, error) {
				if req.Scope != channel.ScopeGroup {
					return "该命令仅在群聊中可用。", nil
				}
				if r.opts.Groups == nil {
					return "群状态服务不可用。", nil
				}
				if err := r.opts.Groups.SetRhythm(ctx, req.ChannelID, req.Scope, req.PeerID, gear.rhythm); err != nil {
					return "", err
				}
				return gear.reply, nil
			},
		})
	}

	r.Register(Spec{
		Name:    "ping",
		MinTier: auth.TierMember,
		Usage:   "/ping",
		Desc:    "延迟检测（入站到回复耗时、通道状态）",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			parts := []string{"pong"}
			if !req.ReceivedAt.IsZero() {
				if d := r.opts.Now().Sub(req.ReceivedAt); d >= 0 {
					parts = append(parts, fmt.Sprintf("入站→回复 %dms", d.Milliseconds()))
				}
			}
			if r.opts.Health != nil && req.ChannelID != "" {
				state := r.opts.Health(req.ChannelID).State
				if state == "" {
					state = "unknown"
				}
				parts = append(parts, "通道 "+state)
			}
			return strings.Join(parts, " · "), nil
		},
	})

	r.Register(Spec{
		Name:    "help",
		MinTier: auth.TierMember,
		Usage:   "/help",
		Desc:    "显示可用命令",
		Run: func(ctx context.Context, req Request, args []string) (string, error) {
			return r.Help(req.Tier), nil
		},
	})
}

const forgetUsage = "用法：/forget [break|archive|delete]\nbreak=断链（默认，数据保留可恢复）；archive=归档快照，不再参与召回；delete=彻底删除（需二次确认 /forget delete confirm）"

const (
	silentUsage      = "用法：/silent [分钟]\n不带参数或 0 解除静音；最长 7 天（10080 分钟）。"
	maxSilentMinutes = 7 * 24 * 60
)

func (r *Router) availableModels() []string {
	if r.opts.Models == nil {
		return nil
	}
	return r.opts.Models.Models()
}
