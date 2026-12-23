package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"

	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
)

func TestClassroomStagingLifecycle(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	lifecycle := fxtest.NewLifecycle(t)
	stage := newClassroomStager(lifecycle, config.Config{}, zap.NewNop())
	if stage.Ready() {
		t.Fatal("constructor started staging")
	}
	lifecycle.RequireStart()
	if !stage.Ready() {
		t.Fatal("stage not ready")
	}
	artifact, err := stage.Build(t.Context(), func(w io.Writer) error {
		_, err := io.WriteString(w, "synthetic")
		if err != nil {
			return fmt.Errorf("fixture write: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lifecycle.RequireStop()
	if stage.Ready() {
		t.Fatal("stager remained ready")
	}
	if _, err = artifact.Read(make([]byte, 1)); err == nil {
		t.Fatal("shutdown did not cancel artifact")
	}
}

func TestClassroomStagingDatabaseIsolation(t *testing.T) {
	first := config.Config{}
	first.Database.Driver = "postgres"
	first.Database.DSN = "postgres://user:DO_NOT_DISCLOSE@localhost/first?sslmode=disable"
	first.Server.Listen = "127.0.0.1:0"
	second := first
	second.Database.DSN = "postgres://user:DO_NOT_DISCLOSE@localhost/second?sslmode=disable"
	a, err := classroomExportDirectory(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := classroomExportDirectory(second)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("distinct databases share cleanup directory")
	}
	first.Database.DSN = "postgres://user:ROTATED@localhost/first?sslmode=disable"
	rotated, err := classroomExportDirectory(first)
	if err != nil {
		t.Fatal(err)
	}
	if rotated != a {
		t.Fatal("credential rotation changed restart identity")
	}
}

func TestClassroomSQLiteDirectoryIdentity(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	first, second := t.TempDir(), t.TempDir()
	cfg := config.Config{}
	cfg.Database.Driver = "sqlite"
	cfg.Database.SQLitePath = "same.db"
	cfg.Server.Listen = "127.0.0.1:0"
	t.Chdir(first)
	relative, err := classroomExportDirectory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(first, "same.db")
	absolute, err := classroomExportDirectory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if relative != absolute {
		t.Error("same physical DB has different namespaces")
	}
	t.Chdir(second)
	cfg.Database.SQLitePath = "same.db"
	other, err := classroomExportDirectory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if other == relative {
		t.Error("different physical DBs share namespace")
	}
}

func TestClassroomSQLiteIdentityFailureDegrades(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	directory := t.TempDir()
	t.Chdir(directory)
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{}
	cfg.Database.Driver = "sqlite"
	cfg.Database.SQLitePath = "relative.db"
	if _, err := classroomExportDirectory(cfg); err == nil {
		t.Fatal("missing current directory accepted")
	}
	lifecycle := fxtest.NewLifecycle(t)
	stage := newClassroomStager(lifecycle, cfg, zap.NewNop())
	lifecycle.RequireStart()
	if stage.Ready() {
		t.Fatal("identity failure advertised readiness")
	}
	lifecycle.RequireStop()
}
