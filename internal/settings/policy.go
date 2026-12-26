package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

const SchemaVersion = 1

var ErrInvalidPolicy = errors.New("invalid room policy")

// Policy is the server-side snapshot for a single room. Durations use Go's
// native time.Duration. Administrative override values use integer milliseconds.
type Policy struct {
	ContextTrackingEnabled bool             `mapstructure:"-"                         json:"context_tracking_enabled,omitempty"`
	CodeExecution          *ExecutionPolicy `mapstructure:"-"                         json:"code_execution,omitempty"`
	ReviewerSecretLength   int              `mapstructure:"-"                         json:"reviewer_secret_length"`
	SchemaVersion          int              `mapstructure:"-"`
	PolicyID               string           `mapstructure:"policy_id"`
	DefaultLanguage        string           `mapstructure:"default_language"`
	AllowedLanguages       []string         `mapstructure:"allowed_languages"`
	TTL                    time.Duration    `mapstructure:"ttl"`
	SessionTTL             time.Duration    `mapstructure:"session_ttl"               json:"session_ttl,omitempty"`
	MaxParticipants        int              `mapstructure:"max_participants"`
	MaxDocumentBytes       int              `mapstructure:"max_document_bytes"`
	MaxSelectionsPerClient int              `mapstructure:"max_selections_per_client"`
	Sync                   Sync             `mapstructure:"sync"`
	History                History          `mapstructure:"history"`
	Presence               Presence         `mapstructure:"presence"`
	Analytics              Analytics        `mapstructure:"analytics"`
}

type Sync struct {
	BatchInterval   time.Duration `mapstructure:"batch_interval"`
	MaxBatchUpdates int           `mapstructure:"max_batch_updates"`
	MaxBatchBytes   int           `mapstructure:"max_batch_bytes"`
	PendingWarning  time.Duration `mapstructure:"pending_warning"`
}

type History struct {
	RefreshInterval        time.Duration `mapstructure:"refresh_interval"         json:"refresh_interval,omitempty"`
	SnapshotEveryRevisions int           `mapstructure:"snapshot_every_revisions"`
	GroupPause             time.Duration `mapstructure:"group_pause"`
	GroupMaxAge            time.Duration `mapstructure:"group_max_age"`
}

type Presence struct {
	UpdateInterval    time.Duration `mapstructure:"update_interval"`
	HeartbeatInterval time.Duration `mapstructure:"heartbeat_interval"`
	TTL               time.Duration `mapstructure:"ttl"`
	CursorIdleTimeout time.Duration `mapstructure:"cursor_idle_timeout" json:"cursor_idle_timeout,omitempty"`
}

type Analytics struct {
	Version                  string        `mapstructure:"version"`
	LargeAdditionChars       int           `mapstructure:"large_addition_chars"`
	LargePasteChars          int           `mapstructure:"large_paste_chars"`
	RapidInputChars          int           `mapstructure:"rapid_input_chars"`
	RapidInputWindow         time.Duration `mapstructure:"rapid_input_window"`
	LargeDeletionRatio       float64       `mapstructure:"large_deletion_ratio"`
	Inactivity               time.Duration `mapstructure:"inactivity"`
	EditsBucketSeconds       int           `mapstructure:"edits_bucket_seconds"`
	TimelineMinorTickSeconds int           `mapstructure:"timeline_minor_tick_seconds"`
	TimelineMajorTickSeconds int           `mapstructure:"timeline_major_tick_seconds"`
}

const (
	defaultRoomTTL                = 7 * 24 * time.Hour
	defaultMaxParticipants        = 32
	defaultMaxDocumentBytes       = 262144
	defaultMaxSelections          = 8
	defaultBatchInterval          = 250 * time.Millisecond
	defaultMaxBatchUpdates        = 64
	defaultMaxBatchBytes          = 1048576
	defaultPendingWarning         = 2 * time.Second
	defaultSnapshotInterval       = 256
	defaultHistoryRefreshInterval = 5 * time.Second
	defaultPresenceInterval       = 100 * time.Millisecond
	defaultHeartbeatInterval      = 15 * time.Second
	defaultPresenceTTL            = 45 * time.Second
	defaultCursorIdleTimeout      = 15 * time.Second
	defaultLargeAddition          = 200
	defaultLargePaste             = 200
	defaultRapidInput             = 80
	defaultDeletionRatio          = 0.3
	defaultInactivity             = 2 * time.Minute
	defaultEditsBucketSeconds     = 60
	defaultMinorTickSeconds       = 300
	defaultMajorTickSeconds       = 600
)

func DefaultPolicy() Policy {
	return Policy{
		SchemaVersion:          SchemaVersion,
		ReviewerSecretLength:   access.MinReviewerLength,
		PolicyID:               "default-v1",
		DefaultLanguage:        pythonLanguage,
		AllowedLanguages:       supportedLanguages(),
		TTL:                    defaultRoomTTL,
		MaxParticipants:        defaultMaxParticipants,
		MaxDocumentBytes:       defaultMaxDocumentBytes,
		MaxSelectionsPerClient: defaultMaxSelections,
		Sync: Sync{
			BatchInterval:   defaultBatchInterval,
			MaxBatchUpdates: defaultMaxBatchUpdates,
			MaxBatchBytes:   defaultMaxBatchBytes,
			PendingWarning:  defaultPendingWarning,
		},
		History: History{
			RefreshInterval:        defaultHistoryRefreshInterval,
			SnapshotEveryRevisions: defaultSnapshotInterval,
			GroupPause:             time.Second,
			GroupMaxAge:            time.Minute,
		},
		Presence: Presence{
			UpdateInterval:    defaultPresenceInterval,
			HeartbeatInterval: defaultHeartbeatInterval,
			TTL:               defaultPresenceTTL,
			CursorIdleTimeout: defaultCursorIdleTimeout,
		},
		Analytics: Analytics{
			Version:                  "heuristics.v1",
			LargeAdditionChars:       defaultLargeAddition,
			LargePasteChars:          defaultLargePaste,
			RapidInputChars:          defaultRapidInput,
			RapidInputWindow:         time.Second,
			LargeDeletionRatio:       defaultDeletionRatio,
			Inactivity:               defaultInactivity,
			EditsBucketSeconds:       defaultEditsBucketSeconds,
			TimelineMinorTickSeconds: defaultMinorTickSeconds,
			TimelineMajorTickSeconds: defaultMajorTickSeconds,
		},
	}
}

// Overrides uses the dotted TOML names of editable fields. A null value
// inherits the lower-priority source. Unknown fields are rejected.
type Overrides map[string]json.RawMessage

func Resolve(base Policy, overrides Overrides) (Policy, error) {
	base.AllowedLanguages = slices.Clone(base.AllowedLanguages)
	if base.CodeExecution != nil {
		execution := *base.CodeExecution
		execution.AllowedLanguages = slices.Clone(execution.AllowedLanguages)
		base.CodeExecution = &execution
	}
	fields := base.fields()
	for key, raw := range overrides {
		field, ok := fields[key]
		if !ok {
			return Policy{}, Invalid(key, "This setting is not supported.", "Reload settings and use a supported field.", ErrInvalidPolicy)
		}
		if err := decodeOverride(raw, field); err != nil {
			return Policy{}, Invalid(key, "The value has the wrong type or is out of range.", "Use the field’s expected type; durations must be positive whole milliseconds.", ErrInvalidPolicy)
		}
	}
	if err := base.validate(); err != nil {
		return Policy{}, err
	}
	return base, nil
}

func decodeOverride(raw json.RawMessage, field any) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if duration, ok := field.(*time.Duration); ok {
		var ms int64
		if err := json.Unmarshal(raw, &ms); err != nil {
			return fmt.Errorf("decode duration in milliseconds: %w", err)
		}
		if ms <= 0 || ms > math.MaxInt64/int64(time.Millisecond) {
			return fmt.Errorf("duration out of range: %w", ErrInvalidPolicy)
		}
		*duration = time.Duration(ms) * time.Millisecond
		return nil
	}
	if err := json.Unmarshal(raw, field); err != nil {
		return fmt.Errorf("decode field: %w", err)
	}
	return nil
}

// DefaultValues provides typed defaults keyed by TOML path for the config loader.
func DefaultValues() map[string]any {
	return policyValues(DefaultPolicy(), false)
}

func PolicyValues(policy Policy) map[string]any { return policyValues(policy, true) }

func policyValues(policy Policy, milliseconds bool) map[string]any {
	fields := policy.fields()
	values := make(map[string]any, len(fields))
	for key, field := range fields {
		switch field := field.(type) {
		case *string:
			values[key] = *field
		case *[]string:
			values[key] = *field
		case *int:
			values[key] = *field
		case *float64:
			values[key] = *field
		case *time.Duration:
			if milliseconds {
				values[key] = field.Milliseconds()
			} else {
				values[key] = *field
			}
		}
	}
	return values
}

func (p *Policy) fields() map[string]any {
	return map[string]any{
		"room_defaults.policy_id":                             &p.PolicyID,
		"room_defaults.default_language":                      &p.DefaultLanguage,
		"room_defaults.allowed_languages":                     &p.AllowedLanguages,
		"room_defaults.ttl":                                   &p.TTL,
		"room_defaults.session_ttl":                           &p.SessionTTL,
		"room_defaults.max_participants":                      &p.MaxParticipants,
		"room_defaults.max_document_bytes":                    &p.MaxDocumentBytes,
		"room_defaults.max_selections_per_client":             &p.MaxSelectionsPerClient,
		"room_defaults.sync.batch_interval":                   &p.Sync.BatchInterval,
		"room_defaults.sync.max_batch_updates":                &p.Sync.MaxBatchUpdates,
		"room_defaults.sync.max_batch_bytes":                  &p.Sync.MaxBatchBytes,
		"room_defaults.sync.pending_warning":                  &p.Sync.PendingWarning,
		"room_defaults.history.snapshot_every_revisions":      &p.History.SnapshotEveryRevisions,
		"room_defaults.history.refresh_interval":              &p.History.RefreshInterval,
		"room_defaults.history.group_pause":                   &p.History.GroupPause,
		"room_defaults.history.group_max_age":                 &p.History.GroupMaxAge,
		"room_defaults.presence.update_interval":              &p.Presence.UpdateInterval,
		"room_defaults.presence.heartbeat_interval":           &p.Presence.HeartbeatInterval,
		"room_defaults.presence.ttl":                          &p.Presence.TTL,
		"room_defaults.presence.cursor_idle_timeout":          &p.Presence.CursorIdleTimeout,
		"room_defaults.analytics.version":                     &p.Analytics.Version,
		"room_defaults.analytics.large_addition_chars":        &p.Analytics.LargeAdditionChars,
		"room_defaults.analytics.large_paste_chars":           &p.Analytics.LargePasteChars,
		"room_defaults.analytics.rapid_input_chars":           &p.Analytics.RapidInputChars,
		"room_defaults.analytics.rapid_input_window":          &p.Analytics.RapidInputWindow,
		"room_defaults.analytics.large_deletion_ratio":        &p.Analytics.LargeDeletionRatio,
		"room_defaults.analytics.inactivity":                  &p.Analytics.Inactivity,
		"room_defaults.analytics.edits_bucket_seconds":        &p.Analytics.EditsBucketSeconds,
		"room_defaults.analytics.timeline_minor_tick_seconds": &p.Analytics.TimelineMinorTickSeconds,
		"room_defaults.analytics.timeline_major_tick_seconds": &p.Analytics.TimelineMajorTickSeconds,
	}
}

// EffectiveSessionTTL supplies the default limit for current and previously saved room policies.
func (p Policy) EffectiveSessionTTL() time.Duration {
	if p.SessionTTL > 0 {
		return min(p.SessionTTL, p.TTL)
	}
	return min(30*24*time.Hour, p.TTL)
}

func (p Policy) validate() error {
	var v Validation
	if p.CodeExecution != nil {
		v.Add(p.CodeExecution.Validate())
	}
	v.Require(p.SchemaVersion == SchemaVersion, "room_defaults", "The policy version is unsupported.", "Reload settings using a compatible application version.")
	v.Require(p.PolicyID != "", "room_defaults.policy_id", "Policy ID cannot be empty.", "Enter a policy name.")
	v.Require(p.TTL > 0, "room_defaults.ttl", "Room retention must be positive.", "Enter a duration in milliseconds greater than zero.")
	for key, value := range map[string]int{
		"max_participants": p.MaxParticipants, "max_document_bytes": p.MaxDocumentBytes,
		"max_selections_per_client": p.MaxSelectionsPerClient,
	} {
		v.Require(value >= 1, "room_defaults."+key, "The limit must be positive.", "Enter a whole number of at least 1.")
	}
	v.Add(p.validateTimings())
	v.Add(p.validateLanguages())
	v.Add(p.Analytics.validate())
	return v.Err(ErrInvalidPolicy)
}

func (p Policy) validateTimings() error {
	var v Validation
	v.Require(p.History.RefreshInterval >= time.Millisecond && p.History.RefreshInterval.Milliseconds() <= math.MaxInt32, "room_defaults.history.refresh_interval", "History refresh interval is out of range.", "Enter whole milliseconds between 1 and 2147483647.")
	v.Require(p.SessionTTL >= 0 && p.SessionTTL <= p.TTL, "room_defaults.session_ttl", "Session lifetime cannot exceed room retention.", "Use null to inherit configuration, or enter positive whole milliseconds no greater than room retention.")
	for key, valid := range map[string]bool{
		"sync.batch_interval": p.Sync.BatchInterval > 0, "sync.pending_warning": p.Sync.PendingWarning > 0,
		"sync.max_batch_updates": p.Sync.MaxBatchUpdates >= 1, "sync.max_batch_bytes": p.Sync.MaxBatchBytes >= 1,
		"history.snapshot_every_revisions": p.History.SnapshotEveryRevisions >= 1,
		"history.group_pause":              p.History.GroupPause > 0, "history.group_max_age": p.History.GroupMaxAge > 0,
		"presence.update_interval":     p.Presence.UpdateInterval > 0,
		"presence.heartbeat_interval":  p.Presence.HeartbeatInterval > 0,
		"presence.cursor_idle_timeout": p.Presence.CursorIdleTimeout >= time.Millisecond,
	} {
		v.Require(valid, "room_defaults."+key, "The value must be positive.", "Enter a whole number of at least 1; durations use milliseconds.")
	}
	v.Require(p.Presence.TTL > p.Presence.HeartbeatInterval, "room_defaults.presence.ttl", "Presence lifetime must exceed its heartbeat interval.", "Increase presence lifetime or decrease the heartbeat interval.")
	return v.Err(ErrInvalidPolicy)
}

func supportedLanguages() []string {
	return []string{"plaintext", pythonLanguage, "go", "cpp", "java", "javascript", "typescript", "sql", "json", "markdown"}
}

func (p Policy) validateLanguages() error {
	var v Validation
	v.Require(slices.Contains(p.AllowedLanguages, p.DefaultLanguage), "room_defaults.default_language", "Default language must be allowed.", "Select an allowed language, or add it to Allowed languages.")
	supported := supportedLanguages()
	seen := make(map[string]bool, len(p.AllowedLanguages))
	for _, language := range p.AllowedLanguages {
		v.Require(slices.Contains(supported, language) && !seen[language], "room_defaults.allowed_languages", "Allowed languages contain an unsupported or duplicate entry.", "Select each supported language at most once.")
		seen[language] = true
	}
	return v.Err(ErrInvalidPolicy)
}

// WithTimelineDefaults fills settings absent from previously saved room policies.
func (a Analytics) WithTimelineDefaults() Analytics {
	if a.EditsBucketSeconds == 0 && a.TimelineMinorTickSeconds == 0 && a.TimelineMajorTickSeconds == 0 {
		a.EditsBucketSeconds = defaultEditsBucketSeconds
		a.TimelineMinorTickSeconds = defaultMinorTickSeconds
		a.TimelineMajorTickSeconds = defaultMajorTickSeconds
	}
	return a
}

func (a Analytics) validate() error {
	var v Validation
	maxSeconds := math.MaxInt64 / int64(time.Second)
	v.Require(a.EditsBucketSeconds > 0 && int64(a.EditsBucketSeconds) <= maxSeconds, "room_defaults.analytics.edits_bucket_seconds", "Edit bucket duration is out of range.", "Enter positive whole seconds within the supported duration range.")
	v.Require(a.TimelineMinorTickSeconds > 0, "room_defaults.analytics.timeline_minor_tick_seconds", "Minor tick duration must be positive.", "Enter whole seconds greater than zero.")
	validMajor := a.TimelineMinorTickSeconds > 0 && a.TimelineMajorTickSeconds > a.TimelineMinorTickSeconds &&
		a.TimelineMajorTickSeconds%a.TimelineMinorTickSeconds == 0 && int64(a.TimelineMajorTickSeconds) <= maxSeconds
	v.Require(validMajor, "room_defaults.analytics.timeline_major_tick_seconds", "Major ticks must be a larger multiple of minor ticks.", "Use a multiple of the minor tick, for example 600 seconds with 300-second minor ticks.")
	v.Require(a.Version != "", "room_defaults.analytics.version", "Analytics version cannot be empty.", "Enter an analytics version name.")
	v.Require(a.LargeDeletionRatio > 0 && a.LargeDeletionRatio <= 1, "room_defaults.analytics.large_deletion_ratio", "Deletion ratio must be greater than 0 and at most 1.", "Use a fraction such as 0.3 for 30 percent.")
	for key, valid := range map[string]bool{
		"rapid_input_window": a.RapidInputWindow > 0, "inactivity": a.Inactivity > 0,
		"large_addition_chars": a.LargeAdditionChars >= 1, "large_paste_chars": a.LargePasteChars >= 1, "rapid_input_chars": a.RapidInputChars >= 1,
	} {
		v.Require(valid, "room_defaults.analytics."+key, "The value must be positive.", "Enter a whole number of at least 1; durations use milliseconds.")
	}
	return v.Err(ErrInvalidPolicy)
}
