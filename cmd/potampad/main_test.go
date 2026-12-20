package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVersion(t *testing.T) {
	isolateEnv(t)
	c := newCommand()
	var b bytes.Buffer
	c.SetOut(&b)
	c.SetArgs([]string{"version"})
	if err := c.Execute(); err != nil || b.String() == "" {
		t.Fatal(err, b.String())
	}
}

func TestCommandLifecycle(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	logPath := filepath.Join(dir, "server.log")
	data := fmt.Sprintf(`
[server]
listen = "127.0.0.1:0"

[database]
driver = "sqlite"
sqlite_path = %q

[[logging.outputs]]
format = "json"
level = "info"
path = %q
`, filepath.Join(dir, "test.db"), logPath)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"config", "validate"}, {"migrate", "status"}, {"migrate", "up"}, {"migrate", "up"}, {"migrate", "status"}} {
		c := newCommand()
		c.SetArgs(append([]string{"--config", path}, args...))
		if err := c.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}

	t.Run("invalid config", func(t *testing.T) {
		for _, args := range [][]string{{"config", "validate"}, {"migrate", "up"}, {"serve"}} {
			c := newCommand()
			c.SetArgs(append([]string{"--config", filepath.Join(dir, "missing.toml")}, args...))
			if err := c.ExecuteContext(t.Context()); err == nil {
				t.Errorf("%v accepted a missing explicit configuration", args)
			}
		}
	})
	t.Run("cancel serve", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c := newCommand()
		c.SetArgs([]string{"--config", path, "serve"})
		done := make(chan error, 1)
		go func() { done <- c.ExecuteContext(ctx) }()

		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			data, _ := os.ReadFile(logPath)
			if bytes.Contains(data, []byte("HTTP listening")) {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("serve stopped before startup: %v", err)
			case <-ctx.Done():
				t.Fatal("serve did not start")
			case <-ticker.C:
			}
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("serve did not stop after cancellation")
		}
	})
}

func isolateEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "POTAMPAD_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
}
