package runtimeconfig

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type settingsRepo struct {
	mu      sync.Mutex
	data    storage.AdminDefaults
	failure error
	calls   int
}

func (r *settingsRepo) AdminDefaults(context.Context) (storage.AdminDefaults, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.data, r.failure
}

func TestRefreshAtomicityLoggingAndMetrics(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	repo := &settingsRepo{data: storage.AdminDefaults{Version: 1}}
	core, logs := observer.New(zap.DebugLevel)
	p := New(cfg, zap.New(core), repo)
	if err := p.Refresh(t.Context(), "startup"); err != nil {
		t.Fatal(err)
	}
	initial := p.Current()
	if initial.Version != 1 {
		t.Fatal(initial)
	}
	for range 20 {
		_ = p.Protection()
	}
	if repo.calls != 1 {
		t.Fatal("cache read touched database")
	}
	repo.data = storage.AdminDefaults{Version: 2, Overrides: settings.Overrides{"protection.limits.create.burst": json.RawMessage("7")}}
	if err := p.Refresh(t.Context(), "admin"); err != nil {
		t.Fatal(err)
	}
	if p.Protection().Limits.Create.Burst != 7 {
		t.Fatal("new policy not applied")
	}
	if err := p.Refresh(t.Context(), "timer"); err != nil {
		t.Fatal(err)
	}
	repo.data = storage.AdminDefaults{Version: 3, Overrides: settings.Overrides{"protection.limits.create.burst": json.RawMessage("0")}}
	if err := p.Refresh(t.Context(), "timer"); err == nil {
		t.Fatal("invalid snapshot published")
	}
	if p.Current().Version != 2 || p.Protection().Limits.Create.Burst != 7 {
		t.Fatal("failed refresh changed snapshot")
	}
	repo.failure = errors.New("private-driver-secret")
	if err := p.Refresh(t.Context(), "timer"); err == nil {
		t.Fatal("missing failure")
	}
	var metric strings.Builder
	p.WriteMetrics(&metric)
	for _, want := range []string{`potampad_config_refresh_runs_total{trigger="timer",result="failure"} 2`, `potampad_config_refresh_runs_total{trigger="admin",result="success"} 1`, "potampad_config_refresh_fields_applied 0"} {
		if !strings.Contains(metric.String(), want) {
			t.Fatalf("missing %s: %s", want, metric.String())
		}
	}
	checkProviderLogs(t, logs)
	p.Current().Settings.Sources["protection.limits.create.burst"] = "mutated"
	if p.Current().Settings.Sources["protection.limits.create.burst"] != "admin" {
		t.Fatal("mutable snapshot escaped")
	}
}

func TestProviderLifecycleAndConcurrentReaders(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeConfig.RefreshInterval = 5 * time.Millisecond
	repo := &settingsRepo{data: storage.AdminDefaults{Version: 1}}
	p := New(cfg, zap.NewNop(), repo)
	if p.Current().Settings.Creation.PublicCreationEnabled != cfg.Creation.PublicCreationEnabled {
		t.Fatal("wrong startup defaults")
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	for range 10 {
		readers.Go(func() {
			for range 100 {
				snapshot := p.Current()
				snapshot.Settings.RoomDefaults.AllowedLanguages[0] = "changed"
				_ = p.Protection()
			}
		})
	}
	readers.Wait()
	repo.mu.Lock()
	repo.data.Version = 2
	repo.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for p.Current().Version != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.Current().Version != 2 {
		t.Fatal("worker did not refresh")
	}
	if p.Current().Settings.RoomDefaults.AllowedLanguages[0] == "changed" {
		t.Fatal("snapshot language mutation escaped")
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	repo.mu.Lock()
	repo.data.Version = 1
	repo.mu.Unlock()
	if err := p.Refresh(t.Context(), "admin"); err == nil {
		t.Fatal("older revision published")
	}
	if p.Current().Version != 2 {
		t.Fatal("active revision rolled back")
	}
}

func TestProviderStartupFailure(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	repo := &settingsRepo{failure: errors.New("offline")}
	p := New(cfg, zap.NewNop(), repo)
	if err := p.Start(t.Context()); err == nil {
		t.Fatal("startup succeeded without database config")
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	repo.failure = nil
	if err := p.Refresh(ctx, "admin"); err == nil {
		t.Fatal("cancelled refresh published")
	}
}

func TestStoredVerificationPreventsHTTPStartupWithRecoveryHint(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.PublicURL = "http://192.168.10.2:8080"
	cfg.Server.AllowInsecureHTTP = true
	const privateKey = "private-stored-key"
	repo := &settingsRepo{data: storage.AdminDefaults{Version: 1, Overrides: settings.Overrides{
		"protection.pow.create_enabled": json.RawMessage("true"), privateKey: json.RawMessage("true"),
	}}}
	core, logs := observer.New(zap.DebugLevel)
	p := New(cfg, zap.New(core), repo)
	err = p.Start(t.Context())
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), config.ProofOfWorkHTTPSHint) || strings.Contains(err.Error(), privateKey) {
		t.Fatalf("unsafe or unhelpful startup error: %v", err)
	}
	failures := logs.FilterMessage("runtime settings refresh failed").All()
	if len(failures) != 1 || failures[0].ContextMap()["verification_error"] != config.ProofOfWorkHTTPSMessage {
		t.Fatal("missing verification startup log")
	}
	raw, err := json.Marshal(failures[0].ContextMap())
	if err != nil || strings.Contains(string(raw), privateKey) {
		t.Fatal("validation log exposes stored override keys")
	}
}

type blockedRepo struct {
	entered, release chan struct{}
	once             sync.Once
}

func (r *blockedRepo) AdminDefaults(context.Context) (storage.AdminDefaults, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.release
	return storage.AdminDefaults{Version: 1}, nil
}

func TestRefreshQueueRespectsCancellation(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	repo := &blockedRepo{entered: make(chan struct{}), release: make(chan struct{})}
	p := New(cfg, zap.NewNop(), repo)
	first := make(chan error, 1)
	go func() { first <- p.Refresh(t.Context(), "timer") }()
	<-repo.entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	second := make(chan error, 1)
	go func() { second <- p.Refresh(ctx, "admin") }()
	select {
	case err := <-second:
		if err == nil {
			t.Fatal("cancelled queued refresh succeeded")
		}
	case <-time.After(100 * time.Millisecond):
		close(repo.release)
		<-first
		t.Fatal("queued request ignored cancellation")
	}
	close(repo.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	var metrics strings.Builder
	p.WriteMetrics(&metrics)
	if !strings.Contains(metrics.String(), `potampad_config_refresh_runs_total{trigger="admin",result="failure"} 1`) {
		t.Fatal("queue failure not counted")
	}
}

func checkProviderLogs(t *testing.T, logs *observer.ObservedLogs) {
	t.Helper()
	changes := logs.FilterMessage("runtime option applied").All()
	found := false
	for _, entry := range changes {
		fields := entry.ContextMap()
		if fields["option"] == "protection.limits.create.burst" && fields["revision"] == int64(2) {
			found = true
		}
	}
	if !found {
		t.Fatal("missing applied field log")
	}
	failures := logs.FilterMessage("runtime settings refresh failed").All()
	if len(failures) != 2 {
		t.Fatal("missing error logs")
	}
	for _, entry := range failures {
		fields := entry.ContextMap()
		for _, key := range []string{"duration", "changed_fields", "stored_revision", "active_revision"} {
			if _, ok := fields[key]; !ok {
				t.Fatalf("missing failure completion field %s", key)
			}
		}
		if trace, _ := entry.ContextMap()["stacktrace"].(string); trace == "" {
			t.Fatal("missing stacktrace")
		}
		if strings.Contains(entry.Message, "private-driver-secret") {
			t.Fatal("driver secret logged")
		}
	}
}
