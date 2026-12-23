package config

import (
	"encoding/json"
	"testing"
)

func TestPreloadPrecedence(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("POTAMPAD_CODE_EXECUTION_PRELOAD_MODE", "parallel")
	t.Setenv("POTAMPAD_CODE_EXECUTION_PRELOAD_TIMEOUT", "12s")
	t.Setenv("POTAMPAD_CODE_EXECUTION_PRELOAD_RETRIES", "4")
	cfg, err := Load(writeConfig(t, "[code_execution]\npreload_mode = \"before_join\"\npreload_retries = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	patch := settingsOverrides(`"lazy"`, "0", "3000")
	dto, err := cfg.ResolveSettings(patch)
	if err != nil {
		t.Fatal(err)
	}
	checkPreloadProjection(t, dto, "lazy", 3000, 0)
	for key := range patch {
		if dto.Sources[key] != "admin" {
			t.Fatalf("source %s: %s", key, dto.Sources[key])
		}
	}
	base, err := cfg.ResolveSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	checkPreloadProjection(t, base, "before_join", 12000, 1)
	if base.Sources["code_execution.preload_mode"] != "toml" || base.Sources["code_execution.preload_timeout"] != "environment" {
		t.Fatalf("lost sources: %+v", base.Sources)
	}
	reset, err := cfg.ResolveSettings(settingsOverrides("null", "null", "null"))
	if err != nil {
		t.Fatal(err)
	}
	checkPreloadProjection(t, reset, "before_join", 12000, 1)
	for _, invalid := range []map[string]json.RawMessage{settingsOverrides(`"fast"`, "2", "3000"), settingsOverrides(`"lazy"`, "6", "3000"), {"code_execution.enabled_by_default": json.RawMessage("true")}} {
		if _, err := cfg.ResolveSettings(invalid); err == nil {
			t.Fatalf("accepted override %+v", invalid)
		}
	}
}

func settingsOverrides(mode, retries, timeout string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"code_execution.preload_mode": json.RawMessage(mode), "code_execution.preload_retries": json.RawMessage(retries), "code_execution.preload_timeout": json.RawMessage(timeout)}
}

func checkPreloadProjection(t *testing.T, dto EditableSettings, mode string, timeout int64, retries int) {
	t.Helper()
	b, _ := json.Marshal(dto.RoomDefaults.CodeExecution)
	var got struct {
		Mode    string `json:"preload_mode"`
		Timeout int64  `json:"preload_timeout"`
		Retries int    `json:"preload_retries"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Mode != mode || got.Timeout != timeout*1000000 || got.Retries != retries {
		t.Fatalf("wrong preparation values %s", b)
	}
}
