package health

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

const (
	maxPendingTransitions = 16
	skippedStatus         = "skipped"
	starting              = "starting"
	disabled              = "disabled"
	databaseUnavailable   = "database_unavailable"
	draining              = "draining"
	running               = "running"
	failed                = "failed"
	degraded              = "degraded"
	probeBudget           = 1500 * time.Millisecond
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
type availability struct {
	enabled bool
	ready   *atomic.Bool
	reason  string
}

type readinessTransition struct {
	ready    bool
	draining bool
	reasons  []string
	checks   []string
}

type Service struct {
	logger        *zap.Logger
	lastReadiness string
	transitions   []readinessTransition
	writing       bool
	observations  map[string]observation
	passive       map[string]availability
	mu            sync.Mutex
	probe         Probe
	drained       chan struct{}
	cancel        context.CancelFunc
	lifecycle     string
	loaded        func() bool
	cached        StorageResult
	completed     time.Time
	flight        chan struct{}
}

func New(probe Probe, loaded func() bool, logger *zap.Logger) *Service {
	return &Service{probe: probe, loaded: loaded, logger: logger.Named("health"), drained: make(chan struct{}), lifecycle: starting, observations: make(map[string]observation), passive: make(map[string]availability)}
}

func (s *Service) MarkRunning() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.lifecycle == starting {
		s.lifecycle = running
		now := time.Now()
		for key, entry := range s.observations {
			if entry.check.CheckedAt == nil {
				entry.since = now
				s.observations[key] = entry
			}
		}
	}
	s.mu.Unlock()
	s.observeReadiness()
}

func (s *Service) BeginDrain() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.lifecycle == draining {
		s.mu.Unlock()
		return
	}
	s.lifecycle = draining
	close(s.drained)
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.observeReadiness()
}

func (s *Service) measure(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	result := s.probe.Diagnose(ctx)
	s.mu.Lock()
	if s.lifecycle != draining {
		s.cached = result
		s.completed = time.Now()
	}
	close(s.flight)
	s.flight = nil
	s.cancel = nil
	s.mu.Unlock()
	s.observeReadiness()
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
		return drainingStorage()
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
		return drainingStorage()
	case <-ctx.Done():
		return StorageResult{Check{Status: failed, Reason: "timeout"}, Check{Status: skippedStatus, Reason: databaseUnavailable}, Check{Status: skippedStatus, Reason: databaseUnavailable}}
	}
}

func drainingStorage() StorageResult {
	c := Check{Status: skippedStatus, Reason: draining}
	return StorageResult{c, c, c}
}

// Readiness evaluates only required checks. Optional components cannot delay
// public readiness or the background metrics collector.
func (s *Service) Readiness(ctx context.Context) Snapshot {
	return s.snapshot(ctx, false)
}

func (s *Service) Snapshot(ctx context.Context) Snapshot {
	return s.snapshot(ctx, true)
}

func (s *Service) snapshot(ctx context.Context, optional bool) Snapshot {
	result := s.storage(ctx)
	loaded := s.loaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifecycle == draining {
		result = drainingStorage()
	}
	checks, ready := requiredChecks(result, s.lifecycle, loaded)
	status := "unavailable"
	if ready {
		status = "ok"
	}
	now := time.Now().UTC()
	if optional {
		s.appendOptional(checks, now)
		if ready {
			for _, c := range checks {
				if c.Status == failed || c.Status == degraded {
					status = degraded
					break
				}
			}
		}
	}
	for key, check := range checks {
		checks[key] = cloneCheck(check)
	}
	return Snapshot{Status: status, Live: true, Ready: ready, CheckedAt: now, Checks: checks}
}

// appendOptional is called with mu held and performs only in-memory reads.
func (s *Service) appendOptional(checks map[string]Check, now time.Time) {
	for key, entry := range s.observations {
		c := entry.check
		since := entry.since
		if c.CheckedAt != nil {
			since = *c.CheckedAt
		}
		if c.Status != disabled && now.Sub(since) > entry.staleAfter {
			c.Status = degraded
			c.Reason = "stale"
		}
		checks[key] = c
	}
	for key, state := range s.passive {
		c := Check{Status: disabled}
		if state.enabled {
			c = Check{Status: failed, Reason: state.reason}
			if state.ready != nil && state.ready.Load() {
				c = Check{Status: "ok"}
			}
		}
		checks[key] = c
	}
}

func requiredChecks(result StorageResult, lifecycle string, loaded bool) (map[string]Check, bool) {
	life := Check{Status: "ok"}
	if lifecycle != running {
		life = Check{Status: failed, Reason: lifecycle}
	}
	settings := Check{Status: "ok"}
	if !loaded {
		settings = Check{Status: failed, Reason: "settings_unavailable"}
	}
	ready := life.Status == "ok" && settings.Status == "ok" && result.Database.Status == "ok" && result.Migrations.Status == "ok" && writable(result.Writable)
	return map[string]Check{"lifecycle": life, "runtime_settings": settings, "database": result.Database, "migrations": result.Migrations, "database_writable": result.Writable}, ready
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

// Passive registers an optional atomic lifecycle observation. The producer
// owns updates to the flag. Snapshot only reads it and never calls producers.
func (s *Service) Passive(key string, enabled bool, ready *atomic.Bool, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passive[key] = availability{enabled: enabled, ready: ready, reason: reason}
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
	loaded := s.loaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	database = s.cached.Database.Status == "ok" && s.cached.Migrations.Status == "ok"
	ready = database && s.lifecycle == running && loaded && writable(s.cached.Writable)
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

// observeReadiness records actual completed measurements and lifecycle
// transitions, independently of any HTTP caller's cancellation. At most one
// writer can be active; a slow log sink cannot block health or draining.
func (s *Service) observeReadiness() {
	loaded := s.loaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.completed.IsZero() && s.lifecycle != draining {
		return
	}
	result, life := s.cached, s.lifecycle
	if life == draining {
		result = drainingStorage()
	}
	checks, ready := requiredChecks(result, life, loaded)
	keys := []string{"lifecycle", "database", "migrations", "runtime_settings", "database_writable"}
	event := readinessTransition{ready: ready, draining: life == draining, reasons: make([]string, 0, len(keys)), checks: make([]string, 0, len(keys))}
	states := make([]string, 0, len(keys))
	for _, key := range keys {
		c := checks[key]
		if c.Status == failed {
			reason := safeReason(c.Reason)
			event.reasons = append(event.reasons, reason)
			event.checks = append(event.checks, key)
			states = append(states, key+"/"+reason)
		}
	}
	if !ready && len(event.reasons) == 0 {
		event.reasons = append(event.reasons, "check_failed")
		states = append(states, "check_failed")
	}
	state := strings.Join(states, ",")
	if ready {
		state = "ready"
	}
	if s.lastReadiness == state {
		return
	}
	s.lastReadiness = state
	// Under sustained log-sink blockage, retain the first queued transitions
	// and the latest state instead of allocating an unbounded queue.
	if len(s.transitions) == maxPendingTransitions {
		s.transitions[len(s.transitions)-1] = event
	} else {
		s.transitions = append(s.transitions, event)
	}
	if !s.writing {
		s.writing = true
		go s.writeTransitions()
	}
}

func (s *Service) writeTransitions() {
	for {
		s.mu.Lock()
		if len(s.transitions) == 0 {
			s.writing = false
			s.mu.Unlock()
			return
		}
		event := s.transitions[0]
		s.transitions[0] = readinessTransition{}
		s.transitions = s.transitions[1:]
		s.mu.Unlock()
		fields := []zap.Field{zap.Bool("ready", event.ready), zap.Strings("reasons", event.reasons), zap.Strings("failed_checks", event.checks)}
		if event.ready || event.draining {
			s.logger.Info("application readiness changed", fields...)
		} else {
			s.logger.Warn("application readiness changed", fields...)
		}
	}
}

func safeReason(reason string) string {
	switch reason {
	case starting, draining, databaseUnavailable, "timeout", "migrations_pending", "unknown_migrations", "migration_check_failed", "settings_unavailable", "database_read_only", "write_check_failed":
		return reason
	default:
		return "check_failed"
	}
}
