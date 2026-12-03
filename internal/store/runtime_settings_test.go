package store

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestRuntimeSettingsWarnsOnReadFailure(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.db.ExecContext(ctx, `CREATE TEMP TABLE platform_settings (name TEXT, value_json TEXT);
		INSERT INTO temp.platform_settings VALUES ('server.max_patch_bytes', '200'), (NULL, '300')`); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	cfg := &config.Config{Server: config.Server{MaxPatchBytes: 100}}
	checkFallback := func() {
		t.Helper()
		if got := db.EffectiveSettings(ctx, cfg).Server.MaxPatchBytes; got != 100 {
			t.Errorf("effective = %d, want 100", got)
		}
		if !strings.Contains(output.String(), "using default runtime settings") {
			t.Errorf("missing fallback warning: %s", output.String())
		}
		output.Reset()
	}
	checkFallback()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkFallback()
}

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
	entries, count, err := db.AuditPage(ctx, 10, 0, "")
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

func TestRuntimeMaxRuntimeRange(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{Server: config.Server{DevPodMaxRuntimeLimitMinutes: 1440}}
	change := func(key string, value json.RawMessage) error {
		_, err := db.ChangeRuntimeSetting(ctx, cfg, "admin", key, value)
		return err
	}
	for _, tc := range []struct{ key, value string }{
		{runtimeLimitKey, "0"}, {runtimeDefaultKey, "-1"}, {runtimeDefaultKey, "2000"},
	} {
		if err := change(tc.key, json.RawMessage(tc.value)); err == nil {
			t.Errorf("accepted %s = %s", tc.key, tc.value)
		}
	}
	if err := change(runtimeLimitKey, json.RawMessage("120")); err != nil {
		t.Fatal(err)
	}
	if err := change(runtimeDefaultKey, json.RawMessage("60")); err != nil {
		t.Fatal(err)
	}
	if err := change(runtimeLimitKey, json.RawMessage("30")); err == nil {
		t.Fatal("accepted a limit below the default")
	}
	effective := db.EffectiveSettings(ctx, cfg).Server
	if effective.DevPodMaxRuntimeMinutes != 60 || effective.DevPodMaxRuntimeLimitMinutes != 120 {
		t.Fatalf("effective runtime settings = %d/%d", effective.DevPodMaxRuntimeMinutes, effective.DevPodMaxRuntimeLimitMinutes)
	}
}
