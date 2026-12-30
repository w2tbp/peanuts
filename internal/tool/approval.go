package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/interaction"
)

// Approver is implemented by interaction.Manager; it posts a one-shot owner
// confirmation card and blocks until the owner clicks allow/deny or it expires.
type Approver interface {
	Approve(ctx context.Context, req interaction.ApprovalRequest) (interaction.ApprovalOutcome, error)
}

// Approval asks the owner to confirm a high-risk operation. Only the owner
// tier can call it, and the approval is valid for a single execution.
type Approval struct {
	Approver Approver
}

func (Approval) Name() string { return "approval" }

func (Approval) Description() string {
	return "高风险操作前向主人发送确认卡片并等待按钮确认（允许一次 / 拒绝）。仅主人可用；未获允许时不要继续执行任何改动。"
}

func (Approval) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"tool":{"type":"string","description":"准备执行的高风险操作或工具名称"},"command":{"type":"string","description":"要执行的命令或操作内容（最多显示 500 字）"},"reason":{"type":"string","description":"申请原因"}},"required":["tool"]}`)
}

func (Approval) MinTier() auth.Tier { return auth.TierOwner }
func (Approval) Scopes() []string   { return []string{"both"} }

func (a Approval) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Tool    string `json:"tool"`
		Command string `json:"command"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("approval: invalid args: %w", err)
	}
	toolName := strings.TrimSpace(args.Tool)
	if toolName == "" {
		return Result{Text: "tool 参数不能为空", IsError: true}, nil
	}
	if a.Approver == nil {
		return Result{Text: "审批功能不可用，未执行任何操作。", IsError: true}, nil
	}
	outcome, err := a.Approver.Approve(ctx, interaction.ApprovalRequest{
		ChannelID: call.ChannelID,
		Scope:     call.Scope,
		PeerID:    call.PeerID,
		SenderID:  call.SenderID,
		Tool:      toolName,
		Command:   strings.TrimSpace(args.Command),
		Reason:    strings.TrimSpace(args.Reason),
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{Text: "审批已取消，未执行任何操作。", IsError: true}, nil
		}
		return Result{Text: "审批失败，未执行任何操作。", IsError: true}, nil
	}
	switch outcome {
	case interaction.ApprovalAllowed:
		return Result{Text: "主人已允许本次操作（一次性），可以继续执行。"}, nil
	case interaction.ApprovalRejected:
		return Result{Text: "主人拒绝了本次操作，未执行任何操作。", IsError: true}, nil
	case interaction.ApprovalTimeout:
		return Result{Text: "审批超时，未收到主人确认，已自动拒绝，未执行任何操作。", IsError: true}, nil
	case interaction.ApprovalCancelled:
		return Result{Text: "审批已取消，未执行任何操作。", IsError: true}, nil
	case interaction.ApprovalUnavailable:
		return Result{Text: "当前渠道不支持按钮审批，无法确认，未执行任何操作。", IsError: true}, nil
	default:
		return Result{Text: "审批状态异常，未执行任何操作。", IsError: true}, nil
	}
}
