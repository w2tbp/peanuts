package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

func TestRuntimeSystemPromptIncludesAttachmentPaths(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "好的"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Logger: discard(),
		ProcessingTimeout: time.Minute,
	})
	_, err = rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "看看这个",
		Attachments: []channel.Attachment{
			{Kind: "image", Filename: "pic.jpg", URL: "https://cdn.example/private-sign?token=secret", LocalPath: "/data/media/qq-main/20261230/abc.png", MIME: "image/png", Size: 42},
			{Kind: "image", Filename: "lost.jpg", URL: "https://cdn.example/lost?token=secret"},
			{Kind: "file", Filename: "report.pdf", LocalPath: "/data/media/qq-main/20261230/def.pdf", Size: 2048},
			{Kind: "voice", ASRText: "今晚吃什么"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	reqs := p.requests()
	if len(reqs) != 1 {
		t.Fatalf("chat calls = %d", len(reqs))
	}
	sys := reqs[0].Messages[0].Content
	for _, want := range []string{
		"[当前消息附件]\n",
		"- 图片（pic.jpg）：本地文件 /data/media/qq-main/20261230/abc.png",
		"- 图片（lost.jpg）：未下载到本地，仅能参考文字描述",
		"- 文件（report.pdf，2.0 KB）：本地文件 /data/media/qq-main/20261230/def.pdf",
		"- 语音转写：今晚吃什么",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q:\n%s", want, sys)
		}
	}
	if strings.Contains(sys, "https://") || strings.Contains(sys, "secret") {
		t.Fatalf("system prompt leaked remote URL: %s", sys)
	}
}
