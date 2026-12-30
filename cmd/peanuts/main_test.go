package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunVersionAndHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("version code = %d stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "peanuts ") || !strings.Contains(out.String(), version) {
		t.Fatalf("version output = %q", out.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"help"}, &out, &errb); code != 0 {
		t.Fatalf("help code = %d", code)
	}
	for _, want := range []string{"serve", "check", "version"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help output missing %q: %q", want, out.String())
		}
	}
}

func TestRunUnknownCommandAndFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"unknown command", []string{"bogus"}, 2, "未知子命令"},
		{"unknown flag", []string{"check", "--nope"}, 2, "flag provided but not defined"},
		{"extra arg", []string{"serve", "extra-arg"}, 2, "多余的参数"},
		{"subcommand help", []string{"check", "-h"}, 0, "Usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(tc.args, &out, &errb)
			if code != tc.code {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.code, out.String(), errb.String())
			}
			combined := out.String() + errb.String()
			if !strings.Contains(combined, tc.want) {
				t.Fatalf("output missing %q: %q", tc.want, combined)
			}
		})
	}
}

func writeCheckConfig(t *testing.T, dir, llmURL string) string {
	t.Helper()
	cfg := fmt.Sprintf(`server:
  listen: 127.0.0.1:0
log:
  level: error
llm:
  default_provider: fake
  default_model: fake-model
  providers:
    fake:
      type: openai-compatible
      base_url: %s/v1
      api_key: test-key
      models: [fake-model]
channels: []
`, llmURL)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestRunCheckOK(t *testing.T) {
	var gotAuth, gotPath string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
	}))
	defer llm.Close()
	dir := t.TempDir()
	writeCheckConfig(t, dir, llm.URL)

	var out, errb bytes.Buffer
	code := run([]string{"check", "--data", dir}, &out, &errb)
	if code != 0 {
		t.Fatalf("code = %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if gotAuth != "Bearer test-key" || gotPath != "/v1/models" {
		t.Fatalf("probe request = %q %q", gotAuth, gotPath)
	}
	for _, want := range []string{"[通过] LLM: 2 个模型可用", "[跳过] 没有启用的通道", "检查通过"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("stdout missing %q:\n%s", want, out.String())
		}
	}
}

func TestRunCheckLLMFailure(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"invalid api key"}}`)
	}))
	defer llm.Close()
	dir := t.TempDir()
	writeCheckConfig(t, dir, llm.URL)

	var out, errb bytes.Buffer
	code := run([]string{"check", "--data", dir}, &out, &errb)
	if code != 1 {
		t.Fatalf("code = %d, want 1\nstdout:\n%s", code, out.String())
	}
	for _, want := range []string{"[失败] LLM", "401", "检查未通过"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("stdout missing %q:\n%s", want, out.String())
		}
	}
}

func TestRunCheckInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run([]string{"check", "--config", filepath.Join(dir, "missing.yaml"), "--data", dir}, &out, &errb)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "配置无效") || !strings.Contains(errb.String(), "read config") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestRunServeConfigError(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run([]string{"serve", "--config", filepath.Join(dir, "missing.yaml"), "--data", dir}, &out, &errb)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "peanuts:") || !strings.Contains(errb.String(), "read config") {
		t.Fatalf("stderr = %q", errb.String())
	}
}
