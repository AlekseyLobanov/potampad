package health

import (
	"context"
	"sync"
	"time"
)

const (
	skippedStatus = "skipped"
	draining      = "draining"
	running       = "running"
	failed        = "failed"
	degraded      = "degraded"
	probeBudget   = 1500 * time.Millisecond
)

type Check struct {
	Status              string     `json:"status"`
	Reason              string     `json:"reason,omitempty"`
	DurationMS          *int64     `json:"duration_ms,omitempty"`
	CheckedAt           *time.Time `json:"checked_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures,omitempty"`
}
type (
	StorageResult struct{ Database, Migrations, Writable Check }
	Snapshot      struct {
		Status    string           `json:"status"`
		Live      bool             `json:"live"`
		Ready     bool             `json:"ready"`
		CheckedAt time.Time        `json:"checked_at"`
		Checks    map[string]Check `json:"checks"`
	}
)

type Probe interface {
	Diagnose(context.Context) StorageResult
}
type observation struct {
	check      Check
	staleAfter time.Duration
	since      time.Time
}
type Service struct {
	observations map[string]observation
	passive      map[string]func() Check
	mu           sync.Mutex
	probe        Probe
	drained      chan struct{}
	cancel       context.CancelFunc
	lifecycle    string
	loaded       func() bool
	cached       StorageResult
	completed    time.Time
	flight       chan struct{}
}

func New(probe Probe, loaded func() bool) *Service {
	return &Service{probe: probe, loaded: loaded, drained: make(chan struct{}), lifecycle: "starting", observations: make(map[string]observation), passive: make(map[string]func() Check)}
}

func (s *Service) MarkRunning() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifecycle == "starting" {
		s.lifecycle = running
		now := time.Now()
		for key, entry := range s.observations {
			if entry.check.CheckedAt == nil {
				entry.since = now
				s.observations[key] = entry
			}
		}
	}
}

func (s *Service) BeginDrain() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifecycle == draining {
		return
	}
	s.lifecycle = draining
	close(s.drained)
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *Service) measure(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	result := s.probe.Diagnose(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifecycle != draining {
		s.cached = result
		s.completed = time.Now()
	}
	close(s.flight)
	s.flight = nil
	s.cancel = nil
}

// startProbe is called with mu held. The lifecycle owns this operation;
// individual request cancellation only interrupts a caller's wait.
func (s *Service) startProbe(parent context.Context) {
	s.flight = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), probeBudget)
	s.cancel = cancel
	go s.measure(ctx, cancel)
}

func (s *Service) storage(ctx context.Context) StorageResult {
	s.mu.Lock()
	if s.lifecycle == draining {
		s.mu.Unlock()
		return skipped(draining)
	}
	if !s.completed.IsZero() && time.Since(s.completed) < time.Second {
		result := s.cached
		s.mu.Unlock()
		return result
	}
	if s.flight == nil {
		s.startProbe(ctx)
	}
	flight := s.flight
	s.mu.Unlock()
	select {
	case <-flight:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.cached
	case <-s.drained:
		return skipped(draining)
	case <-ctx.Done():
		return StorageResult{Check{Status: failed, Reason: "timeout"}, Check{Status: skippedStatus, Reason: "database_unavailable"}, Check{Status: skippedStatus, Reason: "database_unavailable"}}
	}
}

func skipped(reason string) StorageResult {
	c := Check{Status: skippedStatus, Reason: reason}
	return StorageResult{c, c, c}
}

func (s *Service) Snapshot(ctx context.Context) Snapshot {
	result := s.storage(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	lifecycle := Check{Status: "ok"}
	if s.lifecycle != running {
		lifecycle = Check{Status: failed, Reason: s.lifecycle}
	}
	if s.lifecycle == draining {
		result = skipped(draining)
	}
	settings := Check{Status: "ok"}
	if !s.loaded() {
		settings = Check{Status: failed, Reason: "settings_unavailable"}
	}
	ready := lifecycle.Status == "ok" && settings.Status == "ok" && result.Database.Status == "ok" && result.Migrations.Status == "ok" && writable(result.Writable)
	status := "unavailable"
	if ready {
		status = "ok"
	}
	checks := map[string]Check{"lifecycle": lifecycle, "runtime_settings": settings, "database": result.Database, "migrations": result.Migrations, "database_writable": result.Writable}
	now := time.Now().UTC()
	for key, entry := range s.observations {
		c := entry.check
		since := entry.since
		if c.CheckedAt != nil {
			since = *c.CheckedAt
		}
		if c.Status != "disabled" && now.Sub(since) > entry.staleAfter {
			c.Status = degraded
			c.Reason = "stale"
		}
		checks[key] = c
	}
	for key, check := range s.passive {
		checks[key] = check()
	}
	if ready {
		for _, c := range checks {
			if c.Status == failed || c.Status == degraded {
				status = degraded
			}
		}
	}
	for key, check := range checks {
		checks[key] = cloneCheck(check)
	}
	return Snapshot{Status: status, Live: true, Ready: ready, CheckedAt: now, Checks: checks}
}

func (s *Service) Register(key string, interval time.Duration, enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := Check{Status: "unknown"}
	if !enabled {
		c.Status = "disabled"
	}
	s.observations[key] = observation{check: c, staleAfter: interval, since: time.Now()}
}

func (s *Service) Passive(key string, check func() Check) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passive[key] = check
}

func (s *Service) Observe(ctx context.Context, key string, err error) {
	if s == nil || ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.observations[key]
	if !ok || s.lifecycle == draining {
		return
	}
	now := time.Now().UTC()
	entry.check.CheckedAt = &now
	if err == nil {
		entry.check.Status = "ok"
		entry.check.Reason = ""
		entry.check.LastSuccessAt = &now
		entry.check.ConsecutiveFailures = 0
	} else {
		entry.check.Status = degraded
		entry.check.Reason = "last_run_failed"
		entry.check.ConsecutiveFailures++
	}
	s.observations[key] = entry
}

// CurrentReadiness projects the most recent completed storage measurement without
// starting SQL. Lifecycle and loaded settings are always evaluated at read time.
func (s *Service) CurrentReadiness() (database, ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	database = s.cached.Database.Status == "ok" && s.cached.Migrations.Status == "ok"
	ready = database && s.lifecycle == running && s.loaded() && writable(s.cached.Writable)
	return database, ready
}

func writable(check Check) bool {
	return check.Status == "ok" || (check.Status == skippedStatus && check.Reason == "unsupported")
}

func cloneCheck(c Check) Check {
	if c.CheckedAt != nil {
		v := *c.CheckedAt
		c.CheckedAt = &v
	}
	if c.LastSuccessAt != nil {
		v := *c.LastSuccessAt
		c.LastSuccessAt = &v
	}
	if c.DurationMS != nil {
		v := *c.DurationMS
		c.DurationMS = &v
	}
	return c
}
