package command

import (
	"context"
	"fmt"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/session"
)

func keyOf(req Request) session.Key {
	return session.Key{ChannelID: req.ChannelID, Scope: req.Scope, PeerID: req.PeerID}
}

// RegisterBuiltins registers the P0 command set: /new (/reset /clear), /stop,
// /model, /status (/bot-status), /ping, /help.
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
		Desc:    "查看当前会话状态（模型、epoch、运行状态）",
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
				"运行：" + runState,
				"身份：" + req.Tier.String(),
			}
			return strings.Join(lines, "\n"), nil
		},
	})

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

func (r *Router) availableModels() []string {
	if r.opts.Models == nil {
		return nil
	}
	return r.opts.Models.Models()
}
