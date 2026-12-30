package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tts"
)

type fakeSynth struct {
	text string
	file tts.File
	err  error
}

func (f *fakeSynth) Synthesize(ctx context.Context, text string) (tts.File, error) {
	f.text = text
	if f.err != nil {
		return tts.File{}, f.err
	}
	return f.file, nil
}

func TestTTSSendMetadata(t *testing.T) {
	var impl TTSSend
	if impl.Name() != "tts_send" {
		t.Fatalf("name = %q", impl.Name())
	}
	if impl.MinTier() != auth.TierMember {
		t.Fatalf("min tier = %v", impl.MinTier())
	}
	scopes := impl.Scopes()
	if len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", scopes)
	}
	if !strings.Contains(string(impl.Schema()), `"text"`) || !strings.Contains(string(impl.Schema()), `"required":["text"]`) {
		t.Fatalf("schema = %s", impl.Schema())
	}
	if strings.TrimSpace(impl.Description()) == "" {
		t.Fatal("description must not be empty")
	}
}

func TestTTSSendExecute(t *testing.T) {
	synth := &fakeSynth{file: tts.File{
		Path: "/tmp/tts/tts-abc.mp3", Filename: "tts-abc.mp3", MIME: "audio/mpeg", Format: "mp3", Size: 1234,
	}}
	impl := TTSSend{Synth: synth}
	res, err := impl.Execute(context.Background(), Call{
		Scope:  channel.ScopeGroup,
		PeerID: "g1",
		Args:   json.RawMessage(`{"text":"你好"}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError || synth.text != "你好" {
		t.Fatalf("res = %+v synth text=%q", res, synth.text)
	}
	if len(res.Deliver) != 1 {
		t.Fatalf("deliver = %+v", res.Deliver)
	}
	out := res.Deliver[0]
	if out.Scope != channel.ScopeGroup || out.PeerID != "g1" || out.Kind != channel.OutKindMedia || out.Media == nil {
		t.Fatalf("outbound = %+v", out)
	}
	if out.Media.Kind != "voice" || out.Media.Path != "/tmp/tts/tts-abc.mp3" ||
		out.Media.Filename != "tts-abc.mp3" || out.Media.MIMEType != "audio/mpeg" {
		t.Fatalf("media = %+v", out.Media)
	}
	if !strings.Contains(res.Text, "tts-abc.mp3") || !strings.Contains(res.Text, "已发送语音") {
		t.Fatalf("result text = %q", res.Text)
	}
}

func TestTTSSendErrors(t *testing.T) {
	impl := TTSSend{}
	if _, err := impl.Execute(context.Background(), Call{Args: json.RawMessage(`"bad"`)}); err == nil {
		t.Fatal("invalid args should return an error")
	}
	res, err := impl.Execute(context.Background(), Call{Args: json.RawMessage(`{"text":"  "}`)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不能为空") {
		t.Fatalf("empty text = %+v, %v", res, err)
	}

	impl = TTSSend{}
	res, err = impl.Execute(context.Background(), Call{Args: json.RawMessage(`{"text":"hi"}`)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil synth = %+v, %v", res, err)
	}

	cases := []struct {
		err  error
		want string
	}{
		{tts.ErrDisabled, "未开启"},
		{tts.ErrEmptyText, "不能为空"},
		{tts.ErrTextTooLong, "过长"},
		{tts.ErrNoProvider, "未配置提供方"},
		{tts.ErrUnavailable, "提供方不可用"},
		{tts.ErrUnsupportedFormat, "格式"},
		{tts.ErrTimeout, "超时"},
		{fmt.Errorf("%w: x", tts.ErrTimeout), "超时"},
		{context.DeadlineExceeded, "超时"},
		{context.Canceled, "取消"},
		{tts.ErrEmptyAudio, "没有返回音频"},
		{tts.ErrAudioTooLarge, "过大"},
		{fmt.Errorf("%w: x", tts.ErrCallFailed), "调用失败"},
		{tts.ErrWrite, "保存失败"},
		{errors.New("other"), "语音合成失败"},
	}
	for _, tc := range cases {
		synth := &fakeSynth{err: tc.err}
		res, err := (TTSSend{Synth: synth}).Execute(context.Background(), Call{Args: json.RawMessage(`{"text":"hi"}`)})
		if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) || len(res.Deliver) != 0 {
			t.Errorf("err %v => res=%+v err=%v, want text containing %q", tc.err, res, err, tc.want)
		}
	}
}

func TestTTSSendRegistryPermission(t *testing.T) {
	reg := NewRegistry()
	reg.Register(TTSSend{Synth: &fakeSynth{file: tts.File{Path: "p", Filename: "f.mp3", MIME: "audio/mpeg", Size: 1}}})
	if tools := reg.ForTier(auth.TierStranger, channel.ScopeC2C); len(tools) != 0 {
		t.Fatalf("stranger tools = %+v", tools)
	}
	if tools := reg.ForTier(auth.TierMember, channel.ScopeC2C); len(tools) != 1 || tools[0].Name() != "tts_send" {
		t.Fatalf("member tools = %+v", tools)
	}
	if _, err := reg.Execute(context.Background(), "tts_send", Call{Tier: auth.TierStranger, Scope: channel.ScopeC2C, Args: json.RawMessage(`{"text":"hi"}`)}); !errors.Is(err, ErrPermission) {
		t.Fatalf("stranger execute err = %v", err)
	}
	res, err := reg.Execute(context.Background(), "tts_send", Call{
		Tier: auth.TierMember, Scope: channel.ScopeC2C, PeerID: "u1", Args: json.RawMessage(`{"text":"hi"}`),
	})
	if err != nil || res.IsError || len(res.Deliver) != 1 {
		t.Fatalf("member execute = %+v, %v", res, err)
	}
}
