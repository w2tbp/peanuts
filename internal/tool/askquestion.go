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

// QuestionAsker is implemented by interaction.Manager; tools depend on this
// narrow interface so the tool package stays independent of prompt transport.
type QuestionAsker interface {
	Ask(ctx context.Context, req interaction.QuestionRequest) ([]interaction.Answer, error)
}

// AskQuestion lets the model ask the user one or more sequential questions.
// Single-select options with <=10 choices render inline QQ buttons; other
// questions wait for a numbered or free-text reply.
type AskQuestion struct {
	Asker QuestionAsker
}

const (
	askMaxQuestions = 5
	askMaxOptions   = 10
)

func (AskQuestion) Name() string { return "ask_question" }

func (AskQuestion) Description() string {
	return "向当前聊天对象提问并等待回答。可一次依次提 1-5 个问题；带选项的单选题会显示可点击按钮，多选题或开放题需要对方回复编号或文字。适用于需要用户做选择或补充信息后再继续的场景。"
}

func (AskQuestion) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"questions":{"type":"array","description":"依次提问的问题列表（1-5 个）","minItems":1,"maxItems":5,"items":{"type":"object","properties":{"header":{"type":"string","description":"简短主题标题"},"question":{"type":"string","description":"问题正文"},"options":{"type":"array","description":"选项列表；不填则要求自由文本回答；多选时必须提供","maxItems":10,"items":{"type":"object","properties":{"label":{"type":"string","description":"选项文字（按钮最多显示约 10 字）"},"description":{"type":"string","description":"选项补充说明"}},"required":["label"]}},"multi_select":{"type":"boolean","description":"是否允许多选；多选时通过编号文本回复"}},"required":["question"]}}},"required":["questions"]}`)
}

func (AskQuestion) MinTier() auth.Tier { return auth.TierMember }
func (AskQuestion) Scopes() []string   { return []string{"both"} }

func (a AskQuestion) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Questions []struct {
			Header      string `json:"header"`
			Question    string `json:"question"`
			MultiSelect bool   `json:"multi_select"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("ask_question: invalid args: %w", err)
	}
	if len(args.Questions) == 0 {
		return Result{Text: "至少需要提供一个问题", IsError: true}, nil
	}
	if len(args.Questions) > askMaxQuestions {
		return Result{Text: fmt.Sprintf("一次最多提问 %d 个问题", askMaxQuestions), IsError: true}, nil
	}

	qs := make([]interaction.Question, 0, len(args.Questions))
	for i, in := range args.Questions {
		qtext := strings.TrimSpace(in.Question)
		if qtext == "" {
			return Result{Text: fmt.Sprintf("第 %d 个问题的内容不能为空", i+1), IsError: true}, nil
		}
		if len(in.Options) > askMaxOptions {
			return Result{Text: fmt.Sprintf("第 %d 个问题最多提供 %d 个选项", i+1, askMaxOptions), IsError: true}, nil
		}
		if in.MultiSelect && len(in.Options) == 0 {
			return Result{Text: fmt.Sprintf("第 %d 个问题是多选，必须提供选项", i+1), IsError: true}, nil
		}
		q := interaction.Question{
			ID:          fmt.Sprintf("q%d", i+1),
			Header:      strings.TrimSpace(in.Header),
			Question:    qtext,
			MultiSelect: in.MultiSelect,
		}
		for j, opt := range in.Options {
			label := strings.TrimSpace(opt.Label)
			if label == "" {
				return Result{Text: fmt.Sprintf("第 %d 个问题的第 %d 个选项缺少文字", i+1, j+1), IsError: true}, nil
			}
			q.Options = append(q.Options, interaction.QuestionOption{
				Label:       label,
				Description: strings.TrimSpace(opt.Description),
			})
		}
		qs = append(qs, q)
	}

	if a.Asker == nil {
		return Result{Text: "提问功能不可用", IsError: true}, nil
	}
	answers, err := a.Asker.Ask(ctx, interaction.QuestionRequest{
		ChannelID: call.ChannelID,
		Scope:     call.Scope,
		PeerID:    call.PeerID,
		SenderID:  call.SenderID,
		Questions: qs,
	})
	if err != nil {
		switch {
		case errors.Is(err, interaction.ErrAskTimeout):
			return Result{Text: "提问超时，未收到回答。", IsError: true}, nil
		case errors.Is(err, interaction.ErrSuperseded):
			return Result{Text: "提问被新的提问取代，已取消。", IsError: true}, nil
		case errors.Is(err, interaction.ErrAskCancelled), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return Result{Text: "提问已取消。", IsError: true}, nil
		case errors.Is(err, interaction.ErrQuestionUnavailable):
			return Result{Text: "无法发送提问，请稍后再试。", IsError: true}, nil
		default:
			return Result{Text: "提问失败，未收到回答。", IsError: true}, nil
		}
	}

	byID := make(map[string]string, len(qs))
	for _, q := range qs {
		byID[q.ID] = q.Question
	}
	type answerOut struct {
		ID       string   `json:"id"`
		Question string   `json:"question"`
		Selected []string `json:"selected,omitempty"`
		Custom   string   `json:"custom,omitempty"`
	}
	out := make([]answerOut, 0, len(answers))
	for _, ans := range answers {
		out = append(out, answerOut{
			ID:       ans.ID,
			Question: byID[ans.ID],
			Selected: ans.Selected,
			Custom:   ans.Custom,
		})
	}
	payload, err := json.Marshal(map[string]any{"answers": out})
	if err != nil {
		return Result{Text: "提问已完成，但整理回答失败。", IsError: true}, nil
	}
	return Result{Text: string(payload)}, nil
}
