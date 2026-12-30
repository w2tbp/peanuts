package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"peanuts/internal/extension"
)

func TestExtensionsStoreCRUD(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	if _, err := db.GetExtension(ctx, "missing"); !errors.Is(err, extension.ErrNotFound) {
		t.Fatalf("get missing err = %v", err)
	}
	list, err := db.ListExtensions(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	created := time.Unix(1700000000, 0)
	rec := extension.Record{
		Name: "helper",
		Spec: extension.Spec{
			Name: "helper", Transport: extension.TransportHTTP, URL: "https://example.com/mcp",
			ConfigSchema: json.RawMessage(`{"type":"object"}`),
			Config:       map[string]any{"token": "abc", "n": float64(2)},
			Enabled:      true,
			ToolConfig:   map[string]extension.ToolOverride{"echo": {MinTier: "member", Scopes: []string{"group"}}},
		},
		CreatedAt: created,
		UpdatedAt: created.Add(time.Minute),
	}
	if err := db.SaveExtension(ctx, rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := db.GetExtension(ctx, "helper")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "helper" || got.Spec.Transport != extension.TransportHTTP || got.Spec.URL != "https://example.com/mcp" ||
		!got.Spec.Enabled || got.Spec.ToolConfig["echo"].MinTier != "member" ||
		got.Spec.Config["token"] != "abc" || !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(created.Add(time.Minute)) {
		t.Fatalf("got = %+v", got)
	}

	// Upsert keeps created_at, updates spec_json and updated_at.
	rec.Spec.Enabled = false
	rec.Spec.Description = "updated"
	rec.UpdatedAt = created.Add(2 * time.Minute)
	rec.CreatedAt = time.Unix(1800000000, 0) // ignored on conflict
	if err := db.SaveExtension(ctx, rec); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ = db.GetExtension(ctx, "helper")
	if got.Spec.Enabled || got.Spec.Description != "updated" || !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(created.Add(2*time.Minute)) {
		t.Fatalf("updated = %+v", got)
	}

	other := extension.Record{Name: "alpha", Spec: extension.Spec{Name: "alpha", Transport: extension.TransportStdio, Command: "echo"}}
	if err := db.SaveExtension(ctx, other); err != nil {
		t.Fatalf("save other: %v", err)
	}
	list, err = db.ListExtensions(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "helper" {
		t.Fatalf("list = %+v, %v", list, err)
	}

	if err := db.DeleteExtension(ctx, "alpha"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := db.DeleteExtension(ctx, "alpha"); !errors.Is(err, extension.ErrNotFound) {
		t.Fatalf("delete missing err = %v", err)
	}
	if _, err := db.GetExtension(ctx, "alpha"); !errors.Is(err, extension.ErrNotFound) {
		t.Fatalf("get deleted err = %v", err)
	}

	if err := db.SaveExtension(ctx, extension.Record{Spec: extension.Spec{Transport: extension.TransportStdio}}); err == nil {
		t.Fatal("empty name should be rejected")
	}
}
