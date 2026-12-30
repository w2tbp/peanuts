package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/interaction"
	"peanuts/internal/tool"
)

type fakeAsker struct {
	calls   int
	req     interaction.QuestionRequest
	answers []interaction.Answer
	err     error
}

func (f *fakeAsker) Ask(_ context.Context, req interaction.QuestionRequest) ([]interaction.Answer, error) {
	f.calls++
	f.req = req
	return f.answers, f.err
}

func execAsk(t *testing.T, impl tool.AskQuestion, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return impl.Execute(context.Background(), tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1", SenderID: "u1",
		Tier: auth.TierMember, Args: raw,
	})
}

func TestAskQuestionMetadata(t *testing.T) {
	var impl tool.AskQuestion
	if impl.Name() != "ask_question" || impl.MinTier() != auth.TierMember {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", scopes)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if _, ok := schema.Properties["questions"]; !ok {
		t.Fatalf("schema missing questions: %+v", schema)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "questions" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestAskQuestionValidation(t *testing.T) {
	longOpts := make([]map[string]any, 11)
	for i := range longOpts {
		longOpts[i] = map[string]any{"label": "opt"}
	}
	tooManyQs := make([]map[string]any, 6)
	for i := range tooManyQs {
		tooManyQs[i] = map[string]any{"question": "q"}
	}
	cases := []struct {
		name string
		args any
		want string
	}{
		{"no questions", map[string]any{}, "至少"},
		{"empty questions", map[string]any{"questions": []any{}}, "至少"},
		{"too many questions", map[string]any{"questions": tooManyQs}, "最多"},
		{"empty question text", map[string]any{"questions": []any{map[string]any{"question": "  "}}}, "不能为空"},
		{"too many options", map[string]any{"questions": []any{map[string]any{"question": "q", "options": longOpts}}}, "最多提供"},
		{"empty option label", map[string]any{"questions": []any{map[string]any{"question": "q", "options": []any{map[string]any{"label": " "}}}}}, "缺少文字"},
		{"multi without options", map[string]any{"questions": []any{map[string]any{"question": "q", "multi_select": true}}}, "必须提供选项"},
		{"multi empty options", map[string]any{"questions": []any{map[string]any{"question": "q", "multi_select": true, "options": []any{}}}}, "必须提供选项"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asker := &fakeAsker{answers: []interaction.Answer{{ID: "q1", Custom: "x"}}}
			res, err := execAsk(t, tool.AskQuestion{Asker: asker}, tc.args)
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v err=%v, want IsError containing %q", res, err, tc.want)
			}
			if asker.calls != 0 {
				t.Fatalf("asker called %d times on invalid args", asker.calls)
			}
		})
	}
	// Invalid JSON is a hard error.
	_, err := (tool.AskQuestion{Asker: &fakeAsker{}}).Execute(context.Background(), tool.Call{Args: json.RawMessage(`{bad`)})
	if err == nil {
		t.Fatal("invalid JSON should return error")
	}
	// Missing asker is a friendly error.
	res, err := execAsk(t, tool.AskQuestion{}, map[string]any{"questions": []any{map[string]any{"question": "q"}}})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil asker result = %+v err=%v", res, err)
	}
}

func TestAskQuestionSuccess(t *testing.T) {
	validOpt := map[string]any{"label": "A"}
	asker := &fakeAsker{answers: []interaction.Answer{
		{ID: "q1", Selected: []string{"红"}},
		{ID: "q2", Custom: "自定义"},
	}}
	impl := tool.AskQuestion{Asker: asker}
	res, err := execAsk(t, impl, map[string]any{
		"questions": []any{
			map[string]any{
				"header": " 主题 ", "question": " 选颜色 ",
				"options": []any{
					map[string]any{"label": " 红 ", "description": " 热情 "},
					map[string]any{"label": "蓝"},
				},
			},
			map[string]any{"question": "补充", "multi_select": true, "options": []any{validOpt}},
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	if asker.calls != 1 {
		t.Fatalf("asker calls = %d, want 1", asker.calls)
	}
	req := asker.req
	if req.ChannelID != "qq-main" || req.Scope != channel.ScopeGroup || req.PeerID != "g1" || req.SenderID != "u1" {
		t.Fatalf("request context = %+v", req)
	}
	if len(req.Questions) != 2 {
		t.Fatalf("questions = %+v", req.Questions)
	}
	q1 := req.Questions[0]
	if q1.ID != "q1" || q1.Header != "主题" || q1.Question != "选颜色" || q1.MultiSelect || len(q1.Options) != 2 || q1.Options[0].Label != "红" || q1.Options[0].Description != "热情" {
		t.Fatalf("q1 = %+v", q1)
	}
	q2 := req.Questions[1]
	if q2.ID != "q2" || !q2.MultiSelect || len(q2.Options) != 1 {
		t.Fatalf("q2 = %+v", q2)
	}

	var out struct {
		Answers []struct {
			ID       string   `json:"id"`
			Question string   `json:"question"`
			Selected []string `json:"selected"`
			Custom   string   `json:"custom"`
		} `json:"answers"`
	}
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
		t.Fatalf("output not JSON: %q err=%v", res.Text, err)
	}
	if len(out.Answers) != 2 || out.Answers[0].ID != "q1" || out.Answers[0].Question != "选颜色" || out.Answers[0].Selected[0] != "红" || out.Answers[1].Custom != "自定义" {
		t.Fatalf("output = %+v (raw=%s)", out, res.Text)
	}
}

func TestAskQuestionBoundariesAccepted(t *testing.T) {
	qs := make([]map[string]any, 5)
	for i := range qs {
		opts := make([]map[string]any, 10)
		for j := range opts {
			opts[j] = map[string]any{"label": "opt"}
		}
		qs[i] = map[string]any{"question": "q", "options": opts}
	}
	asker := &fakeAsker{}
	res, err := execAsk(t, tool.AskQuestion{Asker: asker}, map[string]any{"questions": qs})
	if err != nil || res.IsError {
		t.Fatalf("boundary result = %+v err=%v", res, err)
	}
	if len(asker.req.Questions) != 5 || len(asker.req.Questions[4].Options) != 10 {
		t.Fatalf("request = %+v", asker.req.Questions)
	}
	if asker.req.Questions[4].ID != "q5" {
		t.Fatalf("last id = %q", asker.req.Questions[4].ID)
	}
}

func TestAskQuestionErrorMapping(t *testing.T) {
	args := map[string]any{"questions": []any{map[string]any{"question": "q"}}}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"timeout", interaction.ErrAskTimeout, "超时"},
		{"cancelled", interaction.ErrAskCancelled, "取消"},
		{"context canceled", context.Canceled, "取消"},
		{"context deadline", context.DeadlineExceeded, "取消"},
		{"superseded", interaction.ErrSuperseded, "取代"},
		{"unavailable", interaction.ErrQuestionUnavailable, "无法发送"},
		{"internal", errors.New("secret internal detail"), "提问失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := execAsk(t, tool.AskQuestion{Asker: &fakeAsker{err: tc.err}}, args)
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v err=%v, want IsError containing %q", res, err, tc.want)
			}
			if strings.Contains(res.Text, "secret") {
				t.Fatalf("internal error leaked: %q", res.Text)
			}
		})
	}
}
