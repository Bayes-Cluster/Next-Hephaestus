package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestRuntimeSettings(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{Server: config.Server{MaxPatchBytes: 100}}
	const key = "server.max_patch_bytes"
	if got := db.EffectiveSettings(ctx, cfg).Server.MaxPatchBytes; got != 100 {
		t.Fatalf("default = %d", got)
	}
	if _, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", key, json.RawMessage("200")); err != nil {
		t.Fatal(err)
	}
	if got := db.EffectiveSettings(ctx, cfg).Server.MaxPatchBytes; got != 200 || cfg.Server.MaxPatchBytes != 100 {
		t.Fatalf("effective = %d, YAML = %d", got, cfg.Server.MaxPatchBytes)
	}
	for _, value := range []string{"null", "\"200\"", "0"} {
		if _, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", key, json.RawMessage(value)); err == nil {
			t.Fatalf("accepted %s", value)
		}
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE platform_settings SET value_json = 'invalid'"); err != nil {
		t.Fatal(err)
	}
	if got := db.EffectiveSettings(ctx, cfg).Server.MaxPatchBytes; got != 100 {
		t.Fatalf("fallback = %d", got)
	}
	if _, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", key, nil); err != nil {
		t.Fatal(err)
	}
	entries, count, err := db.AuditPage(ctx, 10, 0)
	if err != nil || count != 2 {
		t.Fatalf("audit = %v, %d, %v", entries, count, err)
	}
}

func TestRuntimeIdleRangeAndAuditRollback(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{Server: config.Server{DevPodIdleTimeoutMinutes: 60, DevPodMaxIdleTimeoutMinutes: 120}}
	change := func(key string, value json.RawMessage) error {
		_, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", key, value)
		return err
	}
	if err := change(idleMaximumKey, json.RawMessage("180")); err != nil {
		t.Fatal(err)
	}
	if err := change(idleDefaultKey, json.RawMessage("150")); err != nil {
		t.Fatal(err)
	}
	invalid := *cfg
	invalid.Server.DevPodIdleTimeoutMinutes = 150
	want := invalid.ValidateRuntimeSetting(idleMaximumKey).Error()
	if err := change(idleMaximumKey, nil); err != (api.Error{Code: "INVALID_ARGUMENT", Message: want}) {
		t.Fatalf("reset error = %v, want %q", err, want)
	}
	if _, err := db.db.ExecContext(ctx, `CREATE TRIGGER reject_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := change(idleMaximumKey, json.RawMessage("200")); err == nil {
		t.Fatal("update succeeded despite audit failure")
	}
	if got := db.EffectiveSettings(ctx, cfg).Server.DevPodMaxIdleTimeoutMinutes; got != 180 {
		t.Fatalf("maximum after audit rollback = %d", got)
	}
}
