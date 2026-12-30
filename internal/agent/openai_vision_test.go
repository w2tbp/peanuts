package agent_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"peanuts/internal/agent"
)

func TestOpenAICompleteImage(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"一只\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"猫\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	p := agent.NewOpenAI(agent.OpenAIConfig{Name: "vis", BaseURL: srv.URL + "/v1", APIKey: "vision-key"})
	defer p.Wait()

	img := []byte("\x89PNG\r\n\x1a\npayload")
	text, err := p.CompleteImage(context.Background(), "vision-model", "描述图片", img, "image/png")
	if err != nil {
		t.Fatalf("CompleteImage: %v", err)
	}
	if text != "一只猫" {
		t.Fatalf("text = %q", text)
	}
	if gotAuth != "Bearer vision-key" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if gotBody["model"] != "vision-model" || gotBody["stream"] != true {
		t.Fatalf("body model/stream = %v / %v", gotBody["model"], gotBody["stream"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %v", gotBody["messages"])
	}
	user, _ := msgs[0].(map[string]any)
	if user["role"] != "user" {
		t.Fatalf("role = %v", user["role"])
	}
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("content parts = %v", user["content"])
	}
	textPart, _ := parts[0].(map[string]any)
	if textPart["type"] != "text" || textPart["text"] != "描述图片" {
		t.Fatalf("text part = %v", textPart)
	}
	imgPart, _ := parts[1].(map[string]any)
	imgURL, _ := imgPart["image_url"].(map[string]any)
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)
	if imgPart["type"] != "image_url" || imgURL["url"] != wantURL {
		t.Fatalf("image part = %v", imgPart)
	}

	if _, err := p.CompleteImage(context.Background(), "vision-model", "x", nil, "image/png"); err == nil {
		t.Fatal("empty image must error")
	}
}

func TestOpenAICompleteImageError(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"model does not support image"}}`)
	}))
	defer srv.Close()
	p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL + "/v1", RetryBase: 1})
	defer p.Wait()
	_, err := p.CompleteImage(context.Background(), "m", "描述", []byte("img"), "image/png")
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("err = %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("4xx attempts = %d, want 1", attempts.Load())
	}
}
