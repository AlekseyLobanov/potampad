package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestVersionJSON(t *testing.T) {
	c := newCommand()
	var b bytes.Buffer
	c.SetOut(&b)
	c.SetArgs([]string{"--config", "/missing", "version", "--json"})
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(b.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"version", "backend_commit", "frontend_commit"} {
		if _, ok := info[key]; !ok {
			t.Fatalf("missing %s", key)
		}
	}
	if info["version"] != nil {
		t.Fatal(info)
	}
}

func TestMigrationCommands(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	dbDir := filepath.Join(dir, "data")
	dbPath := filepath.Join(dbDir, "test.db")
	config := fmt.Sprintf("[database]\ndriver = \"sqlite\"\nsqlite_path = %q\n", dbPath)
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		c := newCommand()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetArgs(append([]string{"--config", path, "migrate"}, args...))
		err := c.ExecuteContext(t.Context())
		return out.String(), err
	}
	check := func(want ...string) {
		t.Helper()
		out, err := run("check")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range want {
			if !strings.Contains(out, line+"\n") {
				t.Errorf("check output missing %q in %q", line, out)
			}
		}
	}
	check("driver: sqlite", "current version: 00000", "status: uninitialized", "00001 pending 00001_initial.sql")
	if _, err := os.Stat(dbDir); !os.IsNotExist(err) {
		t.Fatalf("check must leave the database directory absent: %v", err)
	}

	for _, step := range []struct {
		args []string
		want []string
	}{
		{[]string{"up", "00002"}, []string{"current version: 00002", "status: pending", "00002 applied 00002_rooms.sql", "00003 pending 00003_history_deadlines.sql"}},
		{[]string{"down"}, []string{"current version: 00001", "00002 pending 00002_rooms.sql"}},
		{[]string{"up"}, []string{"current version: 00021", "status: up-to-date", "00017 applied 00017_group_operations.sql", "00018 applied 00018_group_alias_prefix.sql", "00019 applied 00019_group_review.sql", "00020 applied 00020_flexible_time_window.sql", "00021 applied 00021_group_review_order.sql"}},
		{[]string{"down", "2"}, []string{"current version: 00002", "status: pending", "00003 pending 00003_history_deadlines.sql"}},
		{[]string{"down", "0"}, []string{"current version: 00000", "status: uninitialized"}},
	} {
		if _, err := run(step.args...); err != nil {
			t.Fatalf("%v: %v", step.args, err)
		}
		check(step.want...)
	}
	for _, args := range [][]string{{"up", "x"}, {"up", "0"}, {"up", "999"}, {"down", "--", "-1"}, {"down", "999"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("%v: expected invalid version error", args)
		}
	}
	check("current version: 00000")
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
level = "debug"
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
			if bytes.Contains(data, []byte("HTTP listening")) && bytes.Contains(data, []byte(`"logger":"app.fx","msg":"started"`)) {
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

func TestHealthcheck(t *testing.T) {
	for _, status := range []int{200, 503, 302} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/readyz" {
				t.Errorf("wrong endpoint %s", r.URL.Path)
				w.WriteHeader(http.StatusOK)
				return
			}
			if status == 302 {
				w.Header().Set("Location", "/redirect-target")
			}
			w.WriteHeader(status)
		}))
		c := newCommand()
		c.SetArgs([]string{"healthcheck", "--address", strings.TrimPrefix(srv.URL, "http://")})
		err := c.Execute()
		srv.Close()
		if (err == nil) != (status == 200) {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}

func TestHealthcheckTimeout(t *testing.T) {
	for _, timeout := range []string{"0s", "-1s", "3s"} {
		c := newCommand()
		c.SetArgs([]string{"healthcheck", "--timeout", timeout})
		if err := c.Execute(); err == nil {
			t.Fatal("accepted timeout", timeout)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, address := range []string{addr, "example.com:8080", "bad"} {
		c := newCommand()
		c.SetArgs([]string{"healthcheck", "--address", address, "--timeout", "20ms"})
		if err := c.Execute(); err == nil {
			t.Fatalf("accepted %s", address)
		}
	}
	srv.Close()
	c := newCommand()
	c.SetArgs([]string{"healthcheck", "--address", addr})
	if err := c.Execute(); err == nil {
		t.Fatal("accepted closed port")
	}
}
