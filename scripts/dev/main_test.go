package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mapLookup(values map[string]string) envLookup {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestParseInvocationFlagsOverrideEnv(t *testing.T) {
	inv, err := parseInvocation([]string{
		"build", "-skip-web=false", "-check", "-race=false", "-version", "1.2.3", "-data-dir", "tmp",
	}, mapLookup(map[string]string{
		"SKIP_WEB": "1", "CHECK": "0", "RACE": "true", "VERSION": "9.9.9", "DATA_DIR": "other",
	}))
	if err != nil {
		t.Fatalf("parseInvocation: %v", err)
	}
	if inv.task != "build" || inv.action != "up" {
		t.Errorf("task/action = %q/%q", inv.task, inv.action)
	}
	if inv.opts.skipWeb || !inv.opts.check || inv.opts.race {
		t.Errorf("bool flags = %+v", inv.opts)
	}
	if inv.opts.version != "1.2.3" || inv.opts.dataDir != "tmp" {
		t.Errorf("string flags = %+v", inv.opts)
	}
}

func TestParseInvocationEnvFallback(t *testing.T) {
	inv, err := parseInvocation([]string{"serve"}, mapLookup(map[string]string{
		"SKIP_WEB": "ON", "CHECK": "yes", "RACE": "1", "VERSION": "0.4.0", "DATA_DIR": "/srv/peanuts",
	}))
	if err != nil {
		t.Fatalf("parseInvocation: %v", err)
	}
	want := options{skipWeb: true, check: true, race: true, version: "0.4.0", dataDir: "/srv/peanuts"}
	if inv.opts != want {
		t.Errorf("opts = %+v, want %+v", inv.opts, want)
	}
	inv, err = parseInvocation(nil, mapLookup(nil))
	if err != nil || inv.task != "build" || inv.opts.version != "dev" || inv.opts.dataDir != "data" {
		t.Errorf("defaults = %+v, %v", inv, err)
	}
}

func TestParseInvocationTasksAndActions(t *testing.T) {
	for _, args := range [][]string{
		{"build"}, {"check"}, {"serve"}, {"test"},
		{"deploy"}, {"deploy", "up"}, {"deploy", "down"}, {"deploy", "logs"}, {"deploy", "ps"},
		{"deploy", "logs", "-race=true"},
	} {
		if _, err := parseInvocation(args, mapLookup(nil)); err != nil {
			t.Errorf("parseInvocation(%v) = %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"unknown"}, {"deploy", "restart"}, {"serve", "up"}, {"build", "x", "y"}, {"build", "-bogus"},
	} {
		if _, err := parseInvocation(args, mapLookup(nil)); err == nil {
			t.Errorf("parseInvocation(%v) should fail", args)
		}
	}
	inv, err := parseInvocation([]string{"deploy", "logs"}, mapLookup(nil))
	if err != nil || inv.action != "logs" {
		t.Errorf("deploy action = %+v, %v", inv, err)
	}
}

func TestParseBool(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", " yes ", "On"} {
		if !parseBool(v) {
			t.Errorf("parseBool(%q) = false", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "2"} {
		if parseBool(v) {
			t.Errorf("parseBool(%q) = true", v)
		}
	}
}

func TestBinaryPath(t *testing.T) {
	if got := binaryPath("/repo", "windows"); got != filepath.Join("/repo", "build", "peanuts.exe") {
		t.Errorf("windows binary = %q", got)
	}
	if got := binaryPath("/repo", "linux"); got != filepath.Join("/repo", "build", "peanuts") {
		t.Errorf("linux binary = %q", got)
	}
}

func TestWithEnvDoesNotMutateParent(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("DEEPSEEK_API_KEY", "")
	env := withEnv(os.Environ(), "CGO_ENABLED", "0")
	env = withEnv(env, "DEEPSEEK_API_KEY", "secret")
	if got := os.Getenv("CGO_ENABLED"); got != "1" {
		t.Errorf("parent CGO_ENABLED changed to %q", got)
	}
	if got := os.Getenv("DEEPSEEK_API_KEY"); got != "" {
		t.Errorf("parent key changed to %q", got)
	}
	counts := map[string]int{}
	for _, item := range env {
		name, _, _ := strings.Cut(item, "=")
		if name == "CGO_ENABLED" || name == "DEEPSEEK_API_KEY" {
			counts[item]++
		}
	}
	if counts["CGO_ENABLED=0"] != 1 || counts["DEEPSEEK_API_KEY=secret"] != 1 {
		t.Errorf("child env entries = %v", counts)
	}
}

func TestParseEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peanuts.env")
	content := "# 注释\r\n\r\nDEEPSEEK_API_KEY=\"sk-abc\"\r\nQQ_BOT_APP_ID=\r\nOTHER=a=b\r\nSINGLE='quoted'\r\nNOEQUAL\r\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	env, err := parseEnvFile(path)
	if err != nil {
		t.Fatalf("parseEnvFile: %v", err)
	}
	if env["DEEPSEEK_API_KEY"] != "sk-abc" || env["OTHER"] != "a=b" || env["SINGLE"] != "quoted" {
		t.Errorf("env = %v", env)
	}
	if _, ok := env["NOEQUAL"]; ok {
		t.Error("line without '=' should be ignored")
	}
	if _, err := parseEnvFile(filepath.Join(t.TempDir(), "missing.env")); err != nil {
		t.Errorf("missing file should be empty map: %v", err)
	}
}

func TestResolveAPIKeyFallbackOrder(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, "deploy", "peanuts.env")
	if err := os.WriteFile(envFile, []byte("# c\nDEEPSEEK_API_KEY=from-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Current environment wins over the file.
	if got := resolveAPIKey(root, "linux", mapLookup(map[string]string{"DEEPSEEK_API_KEY": "from-env"})); got != "from-env" {
		t.Errorf("resolveAPIKey = %q, want from-env", got)
	}
	// Otherwise the env file wins (goos=linux avoids the Windows registry lookup).
	if got := resolveAPIKey(root, "linux", mapLookup(nil)); got != "from-file" {
		t.Errorf("resolveAPIKey = %q, want from-file", got)
	}
	if err := os.WriteFile(envFile, []byte("DEEPSEEK_API_KEY=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveAPIKey(root, "linux", mapLookup(nil)); got != "" {
		t.Errorf("empty key should stay empty, got %q", got)
	}
}

func TestEnsureConfigCreatesOnlyOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs", "config.example.yaml"), []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, created, err := ensureConfig(root, "data")
	if err != nil || !created || cfg != filepath.Join(root, "data", "config.yaml") {
		t.Fatalf("ensureConfig = %q, %v, %v", cfg, created, err)
	}
	data, err := os.ReadFile(cfg)
	if err != nil || string(data) != "server: {}\n" {
		t.Fatalf("config content = %q, %v", data, err)
	}
	_, created, err = ensureConfig(root, "data")
	if err != nil || created {
		t.Errorf("second call created = %v, err = %v", created, err)
	}
}

func TestPrepareDeployBootstrapOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "peanuts.env.example"), []byte("KEY=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs", "config.example.yaml"), []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err := prepareDeploy(root)
	if err != nil || len(created) != 2 {
		t.Fatalf("prepareDeploy = %v, %v", created, err)
	}
	for _, f := range created {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("missing generated %s: %v", f, err)
		}
	}
	created, err = prepareDeploy(root)
	if err != nil || len(created) != 0 {
		t.Errorf("second prepareDeploy = %v, %v", created, err)
	}
}

func TestHandleParseErrorHelp(t *testing.T) {
	_, err := parseInvocation([]string{"-h"}, mapLookup(nil))
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("parseInvocation(-h) = %v, want flag.ErrHelp", err)
	}
	var stdout, stderr bytes.Buffer
	if code := handleParseError(err, &stdout, &stderr); code != 0 {
		t.Errorf("help exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "用法:") {
		t.Errorf("help stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("help stderr should be empty, got %q", stderr.String())
	}
}

func TestHandleParseErrorInvalid(t *testing.T) {
	_, err := parseInvocation([]string{"-bogus"}, mapLookup(nil))
	if err == nil || errors.Is(err, flag.ErrHelp) {
		t.Fatalf("parseInvocation(-bogus) = %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := handleParseError(err, &stdout, &stderr); code != 2 {
		t.Errorf("error exit code = %d, want 2", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("error stdout should be empty, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "错误:") || !strings.Contains(stderr.String(), "用法:") {
		t.Errorf("error stderr = %q", stderr.String())
	}
}

func newDeployFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "peanuts.env.example"), []byte("DEEPSEEK_API_KEY=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs", "config.example.yaml"), []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestDeployUpBootstrapsExamples(t *testing.T) {
	root := newDeployFixture(t)
	if err := deployTask(root, invocation{task: "deploy", action: "up"}); err != nil {
		t.Fatalf("deploy up on fresh dir: %v", err)
	}
	for _, rel := range []string{"deploy/peanuts.env", "deploy/data/config.yaml"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Errorf("missing bootstrapped %s: %v", rel, err)
		}
	}
}

func TestDeployNonUpDoesNotBootstrap(t *testing.T) {
	for _, action := range []string{"down", "logs", "ps"} {
		t.Run(action, func(t *testing.T) {
			root := newDeployFixture(t)
			err := deployTask(root, invocation{task: "deploy", action: action})
			if err == nil {
				t.Fatalf("deploy %s on fresh dir should fail", action)
			}
			if !strings.Contains(err.Error(), "尚未初始化") || !strings.Contains(err.Error(), "deploy up") {
				t.Errorf("error = %v", err)
			}
			for _, rel := range []string{"deploy/peanuts.env", "deploy/data/config.yaml"} {
				if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("deploy %s must not create %s (stat err=%v)", action, rel, statErr)
				}
			}
		})
	}
}
