package extension

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/auth"
)

type memStore struct {
	mu      sync.Mutex
	records map[string]Record
	saveErr error
	listErr error
}

func newMemStore() *memStore {
	return &memStore{records: map[string]Record{}}
}

func (s *memStore) ListExtensions(ctx context.Context) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]Record, 0, len(s.records))
	for _, rec := range s.records {
		rec.Spec = copySpec(rec.Spec)
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *memStore) GetExtension(ctx context.Context, name string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[name]
	if !ok {
		return Record{}, ErrNotFound
	}
	rec.Spec = copySpec(rec.Spec)
	return rec, nil
}

func (s *memStore) SaveExtension(ctx context.Context, rec Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	if rec.Name == "" {
		rec.Name = rec.Spec.Name
	}
	rec.Spec = copySpec(rec.Spec)
	s.records[rec.Name] = rec
	return nil
}

func (s *memStore) DeleteExtension(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[name]; !ok {
		return ErrNotFound
	}
	delete(s.records, name)
	return nil
}

const helperConfigSchema = `{
	"type":"object",
	"properties":{
		"token":{"type":"string","title":"访问令牌","secret":true},
		"greeting":{"type":"string","title":"问候语","default":"hi"},
		"retries":{"type":"integer","title":"重试","minimum":1,"maximum":5,"default":2}
	},
	"required":["token"]
}`

func helperSpecInput(name string) SpecInput {
	return SpecInput{
		Name:         name,
		Description:  "测试扩展",
		Transport:    TransportStdio,
		Command:      os.Args[0],
		Args:         helperArgs(),
		Env:          map[string]string{"PEANUTS_MCP_HELPER": "1", "TOKEN": "${token}", "GREETING": "${greeting}"},
		ConfigSchema: json.RawMessage(helperConfigSchema),
		Config:       map[string]any{"token": "s3cret"},
	}
}

func ptr[T any](v T) *T { return &v }

func toolInfoByName(tools []ToolInfo, name string) (ToolInfo, bool) {
	for _, tl := range tools {
		if tl.Name == name {
			return tl, true
		}
	}
	return ToolInfo{}, false
}

func toolSpecByName(tools []ToolSpec, name string) (ToolSpec, bool) {
	for _, tl := range tools {
		if tl.Name == name {
			return tl, true
		}
	}
	return ToolSpec{}, false
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestManagerLifecycle(t *testing.T) {
	store := newMemStore()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var changes atomic.Int32
	m, err := NewManager(ctx, Options{
		Store:    store,
		Version:  "test",
		OnChange: func() { changes.Add(1) },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()

	if list, err := m.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}
	if _, err := m.Install(ctx, helperSpecInput("helper")); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := m.Install(ctx, helperSpecInput("helper")); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate install err = %v", err)
	}
	info, err := m.Get(ctx, "helper")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if info.Enabled || info.Status != StatusDisabled || len(info.Tools) != 0 {
		t.Fatalf("installed info = %+v", info)
	}
	if info.Env["TOKEN"] != MaskedSecret || info.Env["PEANUTS_MCP_HELPER"] != MaskedSecret {
		t.Fatalf("env not masked: %+v", info.Env)
	}
	if info.Config["token"] != MaskedSecret || info.Config["greeting"] != "hi" {
		t.Fatalf("config not masked/defaulted: %+v", info.Config)
	}
	if v, ok := numberValue(info.Config["retries"]); !ok || v != 2 {
		t.Fatalf("retries default = %#v", info.Config["retries"])
	}
	if err := m.Reload(ctx, "helper"); err == nil || !IsInvalid(err) {
		t.Fatalf("reload disabled err = %v", err)
	}

	if err := m.Enable(ctx, "helper"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	info, err = m.Get(ctx, "helper")
	if err != nil {
		t.Fatalf("Get enabled: %v", err)
	}
	if !info.Enabled || info.Status != StatusReady || len(info.Tools) != 5 {
		t.Fatalf("enabled info = %+v", info)
	}
	for _, ti := range info.Tools {
		if ti.MinTier != "owner" || len(ti.Scopes) != 1 || ti.Scopes[0] != "both" || !ti.Enabled || ti.Configured {
			t.Fatalf("default tool policy = %+v", ti)
		}
	}
	tools, err := m.Tools(ctx)
	if err != nil || len(tools) != 5 {
		t.Fatalf("Tools = %v, %v", tools, err)
	}
	echoSpec, ok := toolSpecByName(tools, "mcp_helper_echo")
	if !ok || echoSpec.MinTier != auth.TierOwner || echoSpec.Extension != "helper" || echoSpec.Tool != "echo" {
		t.Fatalf("echo spec = %+v", echoSpec)
	}

	if text, isErr, err := m.CallTool(ctx, "mcp_helper_echo", json.RawMessage(`{"message":"hi"}`)); err != nil || isErr || text != "echo:hi" {
		t.Fatalf("echo call = %q, %v, %v", text, isErr, err)
	}
	if text, isErr, err := m.CallTool(ctx, "mcp_helper_fail", nil); err != nil || !isErr || text != "failed!" {
		t.Fatalf("fail call = %q, %v, %v", text, isErr, err)
	}
	if text, isErr, err := m.CallTool(ctx, "mcp_helper_mixed", json.RawMessage(`{}`)); err != nil || isErr || text != "first\n[图片 image/png]\nres\n[资源链接 link]" {
		t.Fatalf("mixed call = %q, %v, %v", text, isErr, err)
	}
	if text, isErr, err := m.CallTool(ctx, "mcp_helper_env", json.RawMessage(`{}`)); err != nil || isErr || !strings.Contains(text, "token=s3cret") || !strings.Contains(text, "greeting=hi") {
		t.Fatalf("env call = %q, %v, %v", text, isErr, err)
	}
	if _, _, err := m.CallTool(ctx, "mcp_helper_echo", json.RawMessage(`"bad"`)); err == nil || !IsInvalid(err) {
		t.Fatalf("bad args err = %v", err)
	}
	if _, _, err := m.CallTool(ctx, "mcp_helper_unknown", json.RawMessage(`{}`)); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("unknown tool err = %v", err)
	}

	// Tool override: disable echo, then re-enable with member tier and group scope.
	info, err = m.UpdateTool(ctx, "mcp_helper_echo", ToolPatch{
		MinTier: ptr("member"), Scopes: &[]string{"group"}, Enabled: ptr(false),
	})
	if err != nil {
		t.Fatalf("UpdateTool disable: %v", err)
	}
	echoInfo, _ := toolInfoByName(info.Tools, "mcp_helper_echo")
	if !echoInfo.Configured || echoInfo.MinTier != "member" || len(echoInfo.Scopes) != 1 || echoInfo.Scopes[0] != "group" || echoInfo.Enabled {
		t.Fatalf("echo override = %+v", echoInfo)
	}
	tools, _ = m.Tools(ctx)
	if _, ok := toolSpecByName(tools, "mcp_helper_echo"); ok || len(tools) != 4 {
		t.Fatalf("disabled echo still active: %+v", tools)
	}
	if _, _, err := m.CallTool(ctx, "mcp_helper_echo", json.RawMessage(`{"message":"x"}`)); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("disabled tool call err = %v", err)
	}
	info, err = m.UpdateTool(ctx, "mcp_helper_echo", ToolPatch{Enabled: ptr(true)})
	if err != nil {
		t.Fatalf("UpdateTool enable: %v", err)
	}
	echoInfo, _ = toolInfoByName(info.Tools, "mcp_helper_echo")
	if !echoInfo.Enabled || echoInfo.MinTier != "member" || echoInfo.Scopes[0] != "group" {
		t.Fatalf("echo re-enabled = %+v", echoInfo)
	}
	tools, _ = m.Tools(ctx)
	echoSpec, ok = toolSpecByName(tools, "mcp_helper_echo")
	if !ok || echoSpec.MinTier != auth.TierMember || len(echoSpec.Scopes) != 1 || echoSpec.Scopes[0] != "group" {
		t.Fatalf("active echo spec = %+v", echoSpec)
	}
	if _, err := m.UpdateTool(ctx, "mcp_helper_echo", ToolPatch{MinTier: ptr("root")}); err == nil || !IsInvalid(err) {
		t.Fatalf("bad tier err = %v", err)
	}
	if _, err := m.UpdateTool(ctx, "mcp_helper_echo", ToolPatch{Scopes: &[]string{"private"}}); err == nil || !IsInvalid(err) {
		t.Fatalf("bad scopes err = %v", err)
	}
	if _, err := m.UpdateTool(ctx, "nope", ToolPatch{Enabled: ptr(true)}); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("unknown tool override err = %v", err)
	}

	// Update preserves masked secrets and tool overrides while applying new values.
	upd := helperSpecInput("helper")
	upd.Description = "更新后"
	upd.Env = map[string]string{
		"PEANUTS_MCP_HELPER": MaskedSecret,
		"TOKEN":              MaskedSecret,
		"GREETING":           "${greeting}",
		"EXTRA":              "v",
	}
	upd.Config = map[string]any{"token": MaskedSecret, "greeting": "yo"}
	info, err = m.Update(ctx, "helper", upd)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if info.Description != "更新后" || !info.Enabled || info.Status != StatusReady || len(info.Tools) != 5 {
		t.Fatalf("updated info = %+v", info)
	}
	if info.Config["token"] != MaskedSecret || info.Config["greeting"] != "yo" {
		t.Fatalf("updated config = %+v", info.Config)
	}
	echoInfo, _ = toolInfoByName(info.Tools, "mcp_helper_echo")
	if !echoInfo.Configured || echoInfo.MinTier != "member" {
		t.Fatalf("tool override lost on update: %+v", echoInfo)
	}
	stored, _ := store.GetExtension(ctx, "helper")
	if stored.Spec.Env["PEANUTS_MCP_HELPER"] != "1" || stored.Spec.Env["TOKEN"] != "${token}" ||
		stored.Spec.Env["EXTRA"] != "v" || stored.Spec.Config["token"] != "s3cret" ||
		stored.Spec.Config["greeting"] != "yo" {
		t.Fatalf("stored spec after update = %+v", stored.Spec)
	}
	if text, _, err := m.CallTool(ctx, "mcp_helper_env", json.RawMessage(`{}`)); err != nil || !strings.Contains(text, "token=s3cret") || !strings.Contains(text, "greeting=yo") {
		t.Fatalf("env after update = %q, %v", text, err)
	}

	// Reload spawns a fresh process.
	envText, _, err := m.CallTool(ctx, "mcp_helper_env", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("env before reload: %v", err)
	}
	if err := m.Reload(ctx, "helper"); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	envText2, _, err := m.CallTool(ctx, "mcp_helper_env", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("env after reload: %v", err)
	}
	if helperPID(envText) == "" || helperPID(envText) == helperPID(envText2) {
		t.Fatalf("pid did not change across reload: %q vs %q", envText, envText2)
	}

	if err := m.Disable(ctx, "helper"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	info, _ = m.Get(ctx, "helper")
	if info.Enabled || info.Status != StatusDisabled {
		t.Fatalf("disabled info = %+v", info)
	}
	if tools, _ := m.Tools(ctx); len(tools) != 0 {
		t.Fatalf("tools after disable = %+v", tools)
	}
	if _, _, err := m.CallTool(ctx, "mcp_helper_echo", json.RawMessage(`{"message":"x"}`)); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("call after disable err = %v", err)
	}

	// Update with Enabled=false from disabled keeps it disabled; explicit true reconnects.
	upd2 := helperSpecInput("helper")
	upd2.Env = map[string]string{"PEANUTS_MCP_HELPER": "1", "TOKEN": MaskedSecret, "GREETING": "${greeting}"}
	upd2.Config = map[string]any{"token": MaskedSecret, "greeting": "hi"}
	info, err = m.Update(ctx, "helper", upd2)
	if err != nil || info.Status != StatusDisabled || info.Enabled {
		t.Fatalf("update disabled = %+v, %v", info, err)
	}
	upd3 := helperSpecInput("helper")
	upd3.Env = map[string]string{"PEANUTS_MCP_HELPER": "1", "TOKEN": MaskedSecret, "GREETING": "${greeting}"}
	upd3.Config = map[string]any{"token": MaskedSecret, "greeting": "hi"}
	enabled := true
	upd3.Enabled = &enabled
	info, err = m.Update(ctx, "helper", upd3)
	if err != nil || !info.Enabled || info.Status != StatusReady {
		t.Fatalf("update enabled = %+v, %v", info, err)
	}

	if err := m.Uninstall(ctx, "helper"); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := m.Get(ctx, "helper"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after uninstall err = %v", err)
	}
	if _, err := store.GetExtension(ctx, "helper"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("store after uninstall err = %v", err)
	}
	if err := m.Uninstall(ctx, "helper"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("uninstall missing err = %v", err)
	}
	if changes.Load() == 0 {
		t.Fatal("OnChange never called")
	}
}

func helperPID(text string) string {
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "pid=") {
			return strings.TrimPrefix(field, "pid=")
		}
	}
	return ""
}

func TestManagerConnectFailuresAndErrors(t *testing.T) {
	store := newMemStore()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m, err := NewManager(ctx, Options{Store: store})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()

	for _, op := range []struct {
		name string
		fn   func() error
	}{
		{"enable", func() error { return m.Enable(ctx, "missing") }},
		{"disable", func() error { return m.Disable(ctx, "missing") }},
		{"reload", func() error { return m.Reload(ctx, "missing") }},
		{"uninstall", func() error { return m.Uninstall(ctx, "missing") }},
	} {
		if err := op.fn(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s missing err = %v", op.name, err)
		}
	}

	bad := helperSpecInput("badinit")
	bad.Command = os.Args[0]
	bad.Args = helperArgs()
	bad.Env = map[string]string{"PEANUTS_MCP_HELPER": "1", "PEANUTS_MCP_HELPER_MODE": "initfail"}
	bad.Config = map[string]any{"token": "x"}
	info, err := m.Install(ctx, bad)
	if err != nil {
		t.Fatalf("Install failing extension should persist: %v", err)
	}
	if info.Enabled || info.Status != StatusDisabled {
		t.Fatalf("disabled failing info = %+v", info)
	}
	if err := m.Enable(ctx, "badinit"); err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatalf("Enable failing err = %v", err)
	}
	info, _ = m.Get(ctx, "badinit")
	if !info.Enabled || info.Status != StatusError || !strings.Contains(info.LastError, "init failed") {
		t.Fatalf("failed enable info = %+v", info)
	}
	if tools, _ := m.Tools(ctx); len(tools) != 0 {
		t.Fatalf("failed extension exposed tools: %+v", tools)
	}
	if err := m.Reload(ctx, "badinit"); err == nil {
		t.Fatal("Reload failing extension should error")
	}
	if err := m.Disable(ctx, "badinit"); err != nil {
		t.Fatalf("Disable failing: %v", err)
	}
	info, _ = m.Get(ctx, "badinit")
	if info.Enabled || info.Status != StatusDisabled || info.LastError != "" {
		t.Fatalf("disabled failing info = %+v", info)
	}

	// Install with enabled=true and a missing binary stores error status, no error.
	missing := helperSpecInput("missingbin")
	missing.Command = "peanuts-definitely-missing-binary"
	on := true
	missing.Enabled = &on
	missing.ConfigSchema = nil
	missing.Config = nil
	missing.Env = nil
	info, err = m.Install(ctx, missing)
	if err != nil {
		t.Fatalf("Install missing binary: %v", err)
	}
	if !info.Enabled || info.Status != StatusError || info.LastError == "" {
		t.Fatalf("missing binary info = %+v", info)
	}
	if err := m.Uninstall(ctx, "missingbin"); err != nil {
		t.Fatalf("uninstall missingbin: %v", err)
	}

	// Invalid specs are rejected.
	if _, err := m.Install(ctx, SpecInput{Name: "Bad Name", Transport: "stdio", Command: "x"}); err == nil || !IsInvalid(err) {
		t.Fatalf("invalid name err = %v", err)
	}
	noSchema := helperSpecInput("noconfig")
	noSchema.ConfigSchema = nil
	noSchema.Config = nil
	noSchema.Env = map[string]string{"PEANUTS_MCP_HELPER": "1"}
	if _, err := m.Install(ctx, noSchema); err != nil {
		t.Fatalf("install no schema: %v", err)
	}

	// Store errors propagate without leaving ghost entries.
	store.mu.Lock()
	store.saveErr = errors.New("disk full")
	store.mu.Unlock()
	if _, err := m.Install(ctx, helperSpecInput("savefail")); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("save failure err = %v", err)
	}
	if _, err := m.Get(ctx, "savefail"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ghost entry after save failure: %v", err)
	}
	store.mu.Lock()
	store.saveErr = nil
	store.mu.Unlock()
	if err := m.Disable(ctx, "noconfig"); err != nil {
		t.Fatalf("disable noconfig: %v", err)
	}
}

func TestManagerStartRestoresEnabledExtensions(t *testing.T) {
	store := newMemStore()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m1, err := NewManager(ctx, Options{Store: store, Version: "test"})
	if err != nil {
		t.Fatalf("NewManager 1: %v", err)
	}
	on := true
	in := helperSpecInput("persist")
	in.Enabled = &on
	if _, err := m1.Install(ctx, in); err != nil {
		t.Fatalf("Install: %v", err)
	}
	info, _ := m1.Get(ctx, "persist")
	if !info.Enabled || info.Status != StatusReady || len(info.Tools) != 5 {
		t.Fatalf("m1 info = %+v", info)
	}
	if err := m1.Close(); err != nil {
		t.Fatalf("m1 close: %v", err)
	}
	if err := m1.Close(); err != nil {
		t.Fatalf("m1 second close: %v", err)
	}

	m2, err := NewManager(ctx, Options{Store: store, Version: "test"})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	info, _ = m2.Get(ctx, "persist")
	if !info.Enabled || info.Status != StatusStopped || len(info.Tools) != 0 {
		t.Fatalf("loaded info = %+v", info)
	}
	// Add a failing enabled extension to make sure Start tolerates failures.
	bad := helperSpecInput("badstart")
	bad.Env = map[string]string{"PEANUTS_MCP_HELPER": "1", "PEANUTS_MCP_HELPER_MODE": "initfail"}
	bad.Config = map[string]any{"token": "x"}
	bad.Enabled = &on
	if _, err := m2.Install(ctx, bad); err != nil {
		t.Fatalf("install badstart: %v", err)
	}
	m2.Start(ctx)
	// Start launches failing extensions in the background; wait for both the
	// healthy extension's tools and the failing extension's error state.
	waitFor(t, 5*time.Second, func() bool {
		tools, err := m2.Tools(ctx)
		bad, getErr := m2.Get(ctx, "badstart")
		return err == nil && getErr == nil && len(tools) == 5 &&
			bad.Status == StatusError && bad.LastError != ""
	})
	info, _ = m2.Get(ctx, "persist")
	if info.Status != StatusReady {
		t.Fatalf("persist after start = %+v", info)
	}
	badInfo, _ := m2.Get(ctx, "badstart")
	if badInfo.Status != StatusError || badInfo.LastError == "" {
		t.Fatalf("badstart after start = %+v", badInfo)
	}
	if text, _, err := m2.CallTool(ctx, "mcp_persist_env", json.RawMessage(`{}`)); err != nil || !strings.Contains(text, "token=s3cret") {
		t.Fatalf("persist env call = %q, %v", text, err)
	}
	if err := m2.Close(); err != nil {
		t.Fatalf("m2 close: %v", err)
	}
	if tools, _ := m2.Tools(ctx); len(tools) != 0 {
		t.Fatalf("tools after close = %+v", tools)
	}
	// Restart after Close is a no-op and does not reconnect.
	m2.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	if tools, _ := m2.Tools(ctx); len(tools) != 0 {
		t.Fatalf("tools after closed start = %+v", tools)
	}
	if _, err := m2.Get(ctx, "persist"); err == nil {
		t.Fatal("Get after close should fail")
	}
}
