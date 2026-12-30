package logging

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/buildinfo"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

func TestIndependentOutputs(t *testing.T) {
	dir := t.TempDir()
	jsonPath, plainPath := filepath.Join(dir, "json.log"), filepath.Join(dir, "plain.log")
	cfg := config.Logging{Outputs: []config.Output{
		{Format: "json", Level: "debug", Path: jsonPath},
		{Format: "plain", Level: "error", Path: plainPath},
	}}
	logger, cleanup, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	logger.Debug("debug record")
	logger.Named("http").Error("error record")
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), `"msg":"debug record"`) || !strings.Contains(string(first), `"msg":"error record"`) ||
		strings.Contains(string(second), "debug record") || !strings.Contains(string(second), "error record") ||
		strings.Contains(string(second), `"msg":"error record"`) {
		t.Fatalf("unexpected logs: %s / %s", first, second)
	}
	if !strings.Contains(string(first), `"frontend_build_hash":"unknown"`) {
		t.Fatal("missing frontend hash")
	}
	hash := buildHashField().String
	if strings.Count(string(first), `"build_hash":"`+hash+`"`) != 2 ||
		strings.Count(string(second), `"build_hash": "`+hash+`"`) != 1 {
		t.Fatalf("unexpected build hash fields: %s / %s", first, second)
	}
}

func TestRevisionFromBuildInfo(t *testing.T) {
	for _, tt := range []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{name: "missing", want: "unknown"},
		{name: "clean", info: &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: strings.Repeat("a4ea071d", 5)}}}, want: "a4ea071d"},
		{name: "dirty", info: &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.modified", Value: "true"}, {Key: "vcs.revision", Value: strings.Repeat("c82e44ff", 5)},
		}}, want: "c82e44ff-dirty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := buildinfo.New("", buildinfo.Revision(tt.info), "")
			if got := buildinfo.Short(info.Backend, info.BackendDirty); got != tt.want {
				t.Fatalf("revision = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStderrCleanup(t *testing.T) {
	_, cleanup, err := New(config.Logging{Outputs: []config.Output{{Format: "json", Level: "info", Path: "stderr"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidOutput(t *testing.T) {
	for name, output := range map[string]config.Output{
		"bad format": {Format: "xml", Level: "info", Path: "stderr"},
		"bad level":  {Format: "json", Level: "verbose", Path: "stderr"},
		"no level":   {Format: "json", Path: "stderr"},
		"empty path": {Format: "json", Level: "info"},
		"stdout":     {Format: "json", Level: "info", Path: "stdout"},
		"URL":        {Format: "json", Level: "info", Path: "https://example.com/log"},
		"bad file":   {Format: "json", Level: "info", Path: filepath.Join(t.TempDir(), "absent", "app.log")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := New(config.Logging{Outputs: []config.Output{output}}); err == nil {
				t.Fatal("expected logging error")
			}
		})
	}
}

func TestNoOutputs(t *testing.T) {
	if _, _, err := New(config.Logging{}); err == nil {
		t.Fatal("expected missing outputs error")
	}
}

func TestPartialInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	_, cleanup, err := New(config.Logging{Outputs: []config.Output{
		{Format: "json", Level: "info", Path: path},
		{Format: "json", Level: "info", Path: "stdout"},
	}})
	if err == nil || cleanup != nil {
		t.Fatal("expected failure with internal cleanup")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
