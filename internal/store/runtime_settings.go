package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const (
	idleDefaultKey = "server.devpod_idle_timeout_minutes"
	idleMaximumKey = "server.devpod_max_idle_timeout_minutes"
)

const (
	runtimeDefaultKey = "server.devpod_max_runtime_minutes"
	runtimeLimitKey   = "server.devpod_max_runtime_limit_minutes"
)

type runtimeSetting struct {
	key   string
	field func(*config.Config) any
}

var runtimeSettings = []runtimeSetting{
	{"git.allowed_hosts", func(c *config.Config) any { return &c.Git.AllowedHosts }},
	{"git.credential_hosts", func(c *config.Config) any { return &c.Git.CredentialHosts }},
	{"server.max_shm_size", func(c *config.Config) any { return &c.Server.MaxSHMSize }},
	{"server.max_scratch_size", func(c *config.Config) any { return &c.Server.MaxScratchSize }},
	{"server.max_patch_bytes", func(c *config.Config) any { return &c.Server.MaxPatchBytes }},
	{idleDefaultKey, func(c *config.Config) any { return &c.Server.DevPodIdleTimeoutMinutes }},
	{idleMaximumKey, func(c *config.Config) any { return &c.Server.DevPodMaxIdleTimeoutMinutes }},
	{runtimeDefaultKey, func(c *config.Config) any { return &c.Server.DevPodMaxRuntimeMinutes }},
	{runtimeLimitKey, func(c *config.Config) any { return &c.Server.DevPodMaxRuntimeLimitMinutes }},
	{"workload.finished_ttl_seconds", func(c *config.Config) any { return &c.Workload.FinishedTTLSeconds }},
	{"metrics.idle_cpu_threshold", func(c *config.Config) any { return &c.Metrics.IdleCPUThreshold }},
	{"metrics.idle_gpu_threshold", func(c *config.Config) any { return &c.Metrics.IdleGPUThreshold }},
}

type RuntimeSettingValue struct {
	Key       string          `json:"key"`
	Default   json.RawMessage `json:"default"`
	Effective json.RawMessage `json:"effective"`
	Override  json.RawMessage `json:"override"`
}

type runtimeSettingsQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readRuntimeOverrides(ctx context.Context, q runtimeSettingsQuery) (map[string]json.RawMessage, error) {
	rows, err := q.QueryContext(ctx, "SELECT name,value_json FROM platform_settings WHERE value_json IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]json.RawMessage)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("scan runtime override: %w", err)
		}
		values[key] = json.RawMessage(value)
	}
	return values, rows.Err()
}

func (s *Store) EffectiveSettings(ctx context.Context, defaults *config.Config) config.Config {
	effective, _ := s.runtimeSnapshot(ctx, defaults)
	return effective
}

func (s *Store) RuntimeSettings(ctx context.Context, defaults *config.Config) []RuntimeSettingValue {
	effective, applied := s.runtimeSnapshot(ctx, defaults)
	values := make([]RuntimeSettingValue, 0, len(runtimeSettings))
	for _, setting := range runtimeSettings {
		values = append(values, setting.describe(defaults, &effective, applied))
	}
	return values
}

func (s *Store) runtimeSnapshot(ctx context.Context, defaults *config.Config) (config.Config, map[string]bool) {
	if s == nil {
		return *defaults, nil
	}
	overrides, err := readRuntimeOverrides(ctx, s.db)
	if err != nil {
		slog.WarnContext(ctx, "using default runtime settings", "error", err)
		return *defaults, nil
	}
	return resolveRuntimeSettings(defaults, overrides)
}

func resolveRuntimeSettings(defaults *config.Config, overrides map[string]json.RawMessage) (config.Config, map[string]bool) {
	effective, applied := decodeRuntimeSettings(defaults, overrides)
	if effective.ValidateRuntimeSetting(idleDefaultKey) != nil {
		effective.Server.DevPodIdleTimeoutMinutes = defaults.Server.DevPodIdleTimeoutMinutes
		effective.Server.DevPodMaxIdleTimeoutMinutes = defaults.Server.DevPodMaxIdleTimeoutMinutes
		delete(applied, idleDefaultKey)
		delete(applied, idleMaximumKey)
	}
	if effective.ValidateRuntimeSetting(runtimeDefaultKey) != nil {
		effective.Server.DevPodMaxRuntimeMinutes = defaults.Server.DevPodMaxRuntimeMinutes
		effective.Server.DevPodMaxRuntimeLimitMinutes = defaults.Server.DevPodMaxRuntimeLimitMinutes
		delete(applied, runtimeDefaultKey)
		delete(applied, runtimeLimitKey)
	}
	return effective, applied
}

func decodeRuntimeSettings(defaults *config.Config, overrides map[string]json.RawMessage) (config.Config, map[string]bool) {
	effective := *defaults
	applied := make(map[string]bool)
	for _, setting := range runtimeSettings {
		raw := overrides[setting.key]
		if raw == nil {
			continue
		}
		candidate := effective
		if err := setting.decode(&candidate, raw); err != nil {
			continue
		}
		check := candidate
		// Validate each bound independently, then validate the effective pair.
		switch setting.key {
		case idleDefaultKey:
			check.Server.DevPodMaxIdleTimeoutMinutes = check.Server.DevPodIdleTimeoutMinutes
		case idleMaximumKey:
			check.Server.DevPodIdleTimeoutMinutes = 1
		case runtimeDefaultKey:
			check.Server.DevPodMaxRuntimeLimitMinutes = max(check.Server.DevPodMaxRuntimeLimitMinutes, check.Server.DevPodMaxRuntimeMinutes)
		case runtimeLimitKey:
			check.Server.DevPodMaxRuntimeMinutes = 0
		}
		if check.ValidateRuntimeSetting(setting.key) == nil {
			effective = candidate
			applied[setting.key] = true
		}
	}
	return effective, applied
}

func (s runtimeSetting) decode(cfg *config.Config, value json.RawMessage) error {
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return fmt.Errorf("%s requires a non-null value", s.key)
	}
	field := s.field(cfg)
	if hosts, ok := field.(*[]string); ok {
		*hosts = nil // Unmarshal must allocate storage independent of YAML.
	}
	if err := json.Unmarshal(value, field); err != nil {
		return fmt.Errorf("invalid value for %s: %w", s.key, err)
	}
	return nil
}

func (s runtimeSetting) encode(cfg *config.Config) json.RawMessage {
	field := s.field(cfg)
	if hosts, ok := field.(*[]string); ok && *hosts == nil {
		return json.RawMessage("[]")
	}
	// Fields are JSON scalars or string lists with finite numbers.
	value, _ := json.Marshal(field)
	return value
}

func (s runtimeSetting) describe(defaults, effective *config.Config, applied map[string]bool) RuntimeSettingValue {
	value := RuntimeSettingValue{Key: s.key, Default: s.encode(defaults), Effective: s.encode(effective)}
	if applied[s.key] {
		value.Override = value.Effective
	}
	return value
}

func (s *Store) ChangeRuntimeSetting(ctx context.Context, defaults *config.Config, actor, key string, value json.RawMessage) (result RuntimeSettingValue, err error) {
	for _, setting := range runtimeSettings {
		if setting.key == key {
			return s.changeRuntimeSetting(ctx, defaults, actor, setting, value)
		}
	}
	return result, api.Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("unknown runtime setting %q", key)}
}

func (s *Store) changeRuntimeSetting(ctx context.Context, defaults *config.Config, actor string, setting runtimeSetting, value json.RawMessage) (result RuntimeSettingValue, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		// Serialize validation and writes across processes, including SQLite writers.
		if _, err := tx.ExecContext(ctx, "UPDATE schema_migrations SET name=name WHERE name='runtime-settings'"); err != nil {
			return err
		}
		overrides, err := readRuntimeOverrides(ctx, tx)
		if err != nil {
			return err
		}
		effective, applied := decodeRuntimeSettings(defaults, overrides)
		action := "runtime_setting.update"
		next := value
		if value == nil {
			action = "runtime_setting.reset"
			next = setting.encode(defaults)
		}
		if err := setting.decode(&effective, next); err != nil {
			return api.Error{Code: "INVALID_ARGUMENT", Message: err.Error()}
		}
		if err := effective.ValidateRuntimeSetting(setting.key); err != nil {
			return api.Error{Code: "INVALID_ARGUMENT", Message: err.Error()}
		}
		if value == nil {
			delete(applied, setting.key)
			_, err = tx.ExecContext(ctx, s.bind("DELETE FROM platform_settings WHERE name=?"), setting.key)
		} else {
			applied[setting.key] = true
			_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO platform_settings(name,enabled,value_json) VALUES(?,FALSE,?)
				ON CONFLICT(name) DO UPDATE SET value_json=excluded.value_json`), setting.key, string(setting.encode(&effective)))
		}
		if err != nil {
			return err
		}
		result = setting.describe(defaults, &effective, applied)
		return s.audit(ctx, tx, actor, action, setting.key, `{"effective":`+string(result.Effective)+`}`)
	})
	return result, err
}
