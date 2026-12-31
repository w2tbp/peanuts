package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"peanuts/internal/server"
)

func strPtr(s string) *string { return &s }

func TestAdminProviderCRUDProbeAndHotSwitch(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u), "  default_provider: fake\n  default_model: fake-model\n", "", 1)
	})
	defer env.app.Close()
	a := env.app
	ctx := context.Background()

	base := env.llm.URL() + "/v1"
	view, err := a.CreateProvider(ctx, "custom", server.ProviderUpdate{
		Type:    strPtr("openai-compatible"),
		BaseURL: strPtr(base),
		APIKey:  strPtr("local-key"),
		Models:  &[]string{"fake-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.BaseURL != base {
		t.Errorf("base url = %q, want %q", view.BaseURL, base)
	}
	if view.APIKey != server.MaskedSecret || !view.HasAPIKey {
		t.Errorf("api key not masked: %+v", view)
	}
	if view.Sources["base_url"] != "db" {
		t.Errorf("base_url source = %q", view.Sources["base_url"])
	}

	// Duplicate create is rejected.
	if _, err := a.CreateProvider(ctx, "custom", server.ProviderUpdate{Type: strPtr("openai-compatible")}); err == nil {
		t.Fatal("expected conflict for duplicate provider")
	}

	// Probe connectivity.
	res, err := a.ProbeProvider(ctx, "custom")
	if err != nil || !res.OK || res.Models != 2 {
		t.Fatalf("probe = %+v, %v", res, err)
	}

	// Default provider switching takes effect without restart.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{
		Set: map[string]json.RawMessage{
			"llm.default_provider": json.RawMessage(`"custom"`),
			"llm.default_model":    json.RawMessage(`"fake-model"`),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.providerMgr.Current().Name(); got != "custom" {
		t.Fatalf("current provider = %q, want custom", got)
	}
	if !a.providerView("custom").IsDefault {
		t.Error("custom should be marked default")
	}

	// Default provider cannot be deleted before switching away.
	if err := a.DeleteProvider(ctx, "custom"); err == nil {
		t.Fatal("expected conflict deleting default provider")
	}
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{
		Set: map[string]json.RawMessage{"llm.default_provider": json.RawMessage(`"fake"`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteProvider(ctx, "custom"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, p := range a.Providers() {
		if p.Name == "custom" {
			t.Fatal("custom still present after delete")
		}
	}
}

func TestAdminProviderLockedFields(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app

	if _, err := a.UpdateProvider(context.Background(), "fake", server.ProviderUpdate{
		APIKey: strPtr("new-key"),
	}); err == nil {
		t.Fatal("expected error modifying file-locked provider")
	}
	if err := a.DeleteProvider(context.Background(), "fake"); err == nil {
		t.Fatal("expected error deleting file-defined provider")
	}
}
