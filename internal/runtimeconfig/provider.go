package runtimeconfig

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/zap"
)

var errOlderRevision = errors.New("runtime settings revision moved backwards")

// ErrUnavailable is safe to return across lifecycle/logging boundaries.
var ErrUnavailable = errors.New("runtime settings could not be loaded")

const (
	startupTrigger = "startup"
	timerTrigger   = "timer"
	adminTrigger   = "admin"
)

type repository interface {
	AdminDefaults(context.Context) (storage.AdminDefaults, error)
}

// Snapshot is an independently owned copy for consumers of editable defaults.
type Snapshot struct {
	Version  int64
	Settings config.EditableSettings
}

type Provider struct {
	Health    *health.Service
	cfg       config.Config
	repo      repository
	logger    *zap.Logger
	refresh   chan struct{}
	current   atomic.Pointer[Snapshot]
	lifecycle sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	metrics   metrics
}

func New(cfg config.Config, logger *zap.Logger, repo repository) *Provider {
	return &Provider{cfg: cfg, repo: repo, logger: logger.Named("runtimeconfig"), refresh: make(chan struct{}, 1)}
}

// Protection copies only value fields and does not allocate or access storage.
func (p *Provider) Protection() config.Protection {
	if snapshot := p.current.Load(); snapshot != nil {
		return snapshot.Settings.Protection
	}
	return p.cfg.Protection
}

func (p *Provider) Loaded() bool { return p.current.Load() != nil }

func (p *Provider) Current() Snapshot {
	snapshot := p.current.Load()
	if snapshot == nil {
		base, _ := p.cfg.ResolveSettings(nil)
		return Snapshot{Settings: clone(base)}
	}
	return Snapshot{Version: snapshot.Version, Settings: clone(snapshot.Settings)}
}

func clone(in config.EditableSettings) config.EditableSettings {
	out := in
	out.Sources = maps.Clone(in.Sources)
	out.RoomDefaults.AllowedLanguages = slices.Clone(in.RoomDefaults.AllowedLanguages)
	if policy := in.RoomDefaults.CodeExecution; policy != nil {
		policyCopy := *policy
		policyCopy.AllowedLanguages = slices.Clone(policy.AllowedLanguages)
		out.RoomDefaults.CodeExecution = &policyCopy
	}
	return out
}

func (p *Provider) Refresh(ctx context.Context, trigger string) (err error) {
	parent := ctx
	trigger = refreshTrigger(trigger)
	started := time.Now()
	applied := 0
	locked := false
	defer func() {
		p.Health.Observe(parent, "runtime_refresh", err)
		p.metrics.record(trigger, err == nil, applied, time.Since(started))
		if locked {
			<-p.refresh
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, p.cfg.RuntimeConfig.RefreshTimeout)
	defer cancel()
	select {
	case p.refresh <- struct{}{}:
		locked = true
	case <-ctx.Done():
		return p.failure("queue", trigger, fmt.Errorf("wait for runtime refresh: %w", ctx.Err()), started, nil)
	}
	stored, err := p.repo.AdminDefaults(ctx)
	if err != nil {
		return p.failure("load", trigger, fmt.Errorf("load runtime settings: %w", err), started, nil)
	}
	previous := p.current.Load()
	if previous != nil && stored.Version < previous.Version {
		return p.failure("revision", trigger, errOlderRevision, started, stored.Version)
	}
	resolved, err := p.cfg.ResolveSettings(stored.Overrides)
	if err != nil {
		return p.failure("validate", trigger, fmt.Errorf("validate runtime settings: %w", err), started, stored.Version)
	}
	if err = ctx.Err(); err != nil {
		return p.failure("deadline", trigger, fmt.Errorf("refresh runtime settings: %w", err), started, stored.Version)
	}
	next := &Snapshot{Version: stored.Version, Settings: clone(resolved)}
	changed := changedFields(previous, next)
	p.current.Store(next)
	for _, key := range changed {
		var old any
		if previous != nil {
			old = previous.Settings.Values()[key]
		}
		value := next.Settings.Values()[key]
		p.logger.Info("runtime option applied", zap.String("option", key), zap.Any("previous", safeValue(old)), zap.Any("value", safeValue(value)), zap.String("source", next.Settings.Sources[key]), zap.Int64("revision", stored.Version))
	}
	applied = len(changed)
	p.logger.Info("runtime settings refreshed", zap.String("trigger", trigger), zap.String("result", "success"), zap.Int64("stored_revision", stored.Version), zap.Int64("active_revision", stored.Version), zap.Int("changed_fields", applied), zap.Int("applied_fields", applied), zap.Duration("duration", time.Since(started)))
	return nil
}

func changedFields(previous, next *Snapshot) []string {
	values := next.Settings.Values()
	var old map[string]any
	if previous != nil {
		old = previous.Settings.Values()
	}
	changed := make([]string, 0, len(values))
	for key, value := range values {
		if previous == nil || !reflect.DeepEqual(old[key], value) || previous.Settings.Sources[key] != next.Settings.Sources[key] {
			changed = append(changed, key)
		}
	}
	slices.Sort(changed)
	return changed
}

func safeValue(value any) any {
	// Free-form strings may contain operator data. Their option and source are
	// still logged; numeric values and validated lists carry useful diagnostics.
	if _, ok := value.(string); ok {
		return "[redacted]"
	}
	return value
}

func (p *Provider) failure(stage, trigger string, err error, started time.Time, storedRevision any) error {
	fields := append(logging.FailureFields(err), zap.String("stage", stage), zap.String("trigger", trigger), zap.String("result", "failure"), zap.Int("applied_fields", 0), zap.Int("changed_fields", 0), zap.Any("stored_revision", storedRevision), zap.Duration("duration", time.Since(started)), zap.Stack("stacktrace"))
	if active := p.current.Load(); active != nil {
		fields = append(fields, zap.Int64("active_revision", active.Version))
	} else {
		fields = append(fields, zap.Any("active_revision", nil))
	}
	if proofOfWorkHTTPSFailure(err) {
		fields = append(fields, zap.String("verification_error", config.ProofOfWorkHTTPSMessage), zap.String("hint", config.ProofOfWorkHTTPSHint))
	}
	p.logger.Error("runtime settings refresh failed", fields...)
	return err
}

// Only fixed, allowlisted validation messages cross the startup/logging boundary.
// Other validation errors can contain private keys from stored overrides.
func proofOfWorkHTTPSFailure(err error) bool {
	invalid, ok := errors.AsType[*settings.ValidationError](err)
	if !ok {
		return false
	}
	for _, issue := range invalid.Issues {
		if (issue.Field == "protection.pow.create_enabled" || issue.Field == "protection.pow.export_enabled") && issue.Message == config.ProofOfWorkHTTPSMessage {
			return true
		}
	}
	return false
}

func refreshTrigger(trigger string) string {
	switch trigger {
	case startupTrigger, adminTrigger:
		return trigger
	default:
		return timerTrigger
	}
}

func (p *Provider) Start(ctx context.Context) error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.cancel != nil {
		return nil
	}
	if err := p.Refresh(ctx, startupTrigger); err != nil {
		if proofOfWorkHTTPSFailure(err) {
			return fmt.Errorf("initialize runtime settings: %w: %s %s", ErrUnavailable, config.ProofOfWorkHTTPSMessage, config.ProofOfWorkHTTPSHint)
		}
		return fmt.Errorf("initialize runtime settings: %w", ErrUnavailable)
	}
	worker, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p.cancel = cancel
	p.done = make(chan struct{})
	go p.run(worker, p.done)
	return nil
}

func (p *Provider) run(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(p.cfg.RuntimeConfig.RefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = p.Refresh(ctx, timerTrigger)
		}
	}
}

func (p *Provider) Stop(ctx context.Context) error {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.cancel == nil {
		return nil
	}
	p.cancel()
	select {
	case <-p.done:
		p.cancel = nil
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop runtime settings worker: %w", ctx.Err())
	}
}
