package config

import (
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const (
	ProofOfWorkHTTPSMessage = "Proof-of-work verification requires HTTPS (browser Web Crypto is unavailable on LAN HTTP)."
	ProofOfWorkHTTPSHint    = "Disable verification in configuration and administrator settings before switching to LAN HTTP, or restore an HTTPS server.public_url and restart the backend."
)

const (
	defaultTrackerCapacity  = 4096
	defaultIdleTTL          = 5 * time.Minute
	defaultProofTTL         = 2 * time.Minute
	defaultProofConcurrency = 2
	defaultCoarseMultiplier = 10
	defaultEntryRate        = 120
	defaultReviewRate       = 30
	defaultLinkRate         = 10
	defaultAuthRate         = 60
	defaultCreateCost       = 25000
	defaultExportCost       = 37500
	defaultRefreshInterval  = 15 * time.Second
	defaultRefreshTimeout   = 2 * time.Second
)

// RuntimeConfig controls startup-only scheduling of database settings refreshes.
type RuntimeConfig struct {
	RefreshInterval time.Duration `mapstructure:"refresh_interval"`
	RefreshTimeout  time.Duration `mapstructure:"refresh_timeout"`
}

// Rate is a sustained per-minute budget with an independent short burst.
type Rate struct {
	PerMinute float64 `mapstructure:"per_minute" json:"per_minute"`
	Burst     int     `mapstructure:"burst"      json:"burst"`
}

type Limits struct {
	Create            Rate `mapstructure:"create"             json:"create"`
	Join              Rate `mapstructure:"join"               json:"join"`
	Reviewer          Rate `mapstructure:"reviewer"           json:"reviewer"`
	ReviewerLink      Rate `mapstructure:"reviewer_link"      json:"reviewer_link"`
	AdminLogin        Rate `mapstructure:"admin_login"        json:"admin_login"`
	APIAuth           Rate `mapstructure:"api_auth"           json:"api_auth"`
	Telemetry         Rate `mapstructure:"telemetry"          json:"telemetry"`
	Execution         Rate `mapstructure:"execution"          json:"execution"`
	ExecutionTerminal Rate `mapstructure:"execution_terminal" json:"execution_terminal"`
	Challenge         Rate `mapstructure:"challenge"          json:"challenge"`
	Verify            Rate `mapstructure:"verify"             json:"verify"`
}

type ProofOfWork struct {
	CreateEnabled bool          `mapstructure:"create_enabled" json:"create_enabled"`
	ExportEnabled bool          `mapstructure:"export_enabled" json:"export_enabled"`
	CreateCost    int           `mapstructure:"create_cost"    json:"create_cost"`
	ExportCost    int           `mapstructure:"export_cost"    json:"export_cost"`
	TTL           time.Duration `mapstructure:"ttl"            json:"ttl"`
	MaxConcurrent int           `mapstructure:"max_concurrent" json:"max_concurrent"`
	Secret        string        `mapstructure:"secret"         json:"-"`
	SecretFile    string        `mapstructure:"secret_file"    json:"-"`
}

// Protection is global runtime policy, never a room's saved policy.
type Protection struct {
	CoarseMultiplier int           `mapstructure:"coarse_multiplier" json:"coarse_multiplier"`
	TrackerCapacity  int           `mapstructure:"tracker_capacity"  json:"tracker_capacity"`
	IdleTTL          time.Duration `mapstructure:"idle_ttl"          json:"idle_ttl"`
	Limits           Limits        `mapstructure:"limits"            json:"limits"`
	PoW              ProofOfWork   `mapstructure:"pow"               json:"pow"`
}

func DefaultProtection() Protection {
	rate := func(n int) Rate { return Rate{PerMinute: float64(n), Burst: n} }
	return Protection{
		CoarseMultiplier: defaultCoarseMultiplier, TrackerCapacity: defaultTrackerCapacity, IdleTTL: defaultIdleTTL,
		Limits: Limits{Create: rate(defaultEntryRate), Join: rate(defaultEntryRate), Reviewer: rate(defaultReviewRate), ReviewerLink: rate(defaultLinkRate), AdminLogin: rate(defaultLinkRate), APIAuth: rate(defaultAuthRate), Telemetry: rate(defaultReviewRate), Execution: rate(defaultEntryRate), ExecutionTerminal: rate(defaultEntryRate), Challenge: rate(defaultEntryRate), Verify: rate(defaultEntryRate)},
		PoW:    ProofOfWork{CreateCost: defaultCreateCost, ExportCost: defaultExportCost, TTL: defaultProofTTL, MaxConcurrent: defaultProofConcurrency},
	}
}

func (p Protection) Rate(scope string) Rate {
	switch scope {
	case "create":
		return p.Limits.Create
	case "join":
		return p.Limits.Join
	case "reviewer":
		return p.Limits.Reviewer
	case "reviewer_link":
		return p.Limits.ReviewerLink
	case "admin_login":
		return p.Limits.AdminLogin
	case "api_auth":
		return p.Limits.APIAuth
	case "telemetry":
		return p.Limits.Telemetry
	case "execution":
		return p.Limits.Execution
	case "execution_terminal":
		return p.Limits.ExecutionTerminal
	case "challenge":
		return p.Limits.Challenge
	case "verify":
		return p.Limits.Verify
	default:
		return Rate{}
	}
}

func (p *Protection) rateFields() map[string]*Rate {
	return map[string]*Rate{"create": &p.Limits.Create, "join": &p.Limits.Join, "reviewer": &p.Limits.Reviewer, "reviewer_link": &p.Limits.ReviewerLink, "admin_login": &p.Limits.AdminLogin, "api_auth": &p.Limits.APIAuth, "telemetry": &p.Limits.Telemetry, "execution": &p.Limits.Execution, "execution_terminal": &p.Limits.ExecutionTerminal, "challenge": &p.Limits.Challenge, "verify": &p.Limits.Verify}
}

func (p *Protection) fields() map[string]any {
	fields := map[string]any{
		"coarse_multiplier": &p.CoarseMultiplier,
		"tracker_capacity":  &p.TrackerCapacity, "idle_ttl": &p.IdleTTL,
		"pow.create_enabled": &p.PoW.CreateEnabled, "pow.export_enabled": &p.PoW.ExportEnabled,
		"pow.create_cost": &p.PoW.CreateCost, "pow.export_cost": &p.PoW.ExportCost,
		"pow.ttl": &p.PoW.TTL, "pow.max_concurrent": &p.PoW.MaxConcurrent,
	}
	for name, rate := range p.rateFields() {
		fields["limits."+name+".per_minute"] = &rate.PerMinute
		fields["limits."+name+".burst"] = &rate.Burst
	}
	return fields
}

func (p *Protection) field(key string) any { return p.fields()[strings.TrimPrefix(key, "protection.")] }

// Values returns the public, editable dotted keys; durations are milliseconds.
func (p Protection) Values() map[string]any {
	values := make(map[string]any)
	for key, ptr := range p.fields() {
		value := reflect.ValueOf(ptr).Elem().Interface()
		if duration, ok := value.(time.Duration); ok {
			value = duration.Milliseconds()
		}
		values["protection."+key] = value
	}
	return values
}

const (
	maxCoarseMultiplier = 100
	maxTrackerCapacity  = 1000000
	maxRate             = 1000000
	minRate             = 0.01
	maxBurst            = 100000
	maxProofCost        = 1000000
	maxProofConcurrency = 128
	maxProofTTL         = 10 * time.Minute
)

func (p Protection) validate(unavailable string) error {
	var v settings.Validation
	v.Require(p.CoarseMultiplier >= 1 && p.CoarseMultiplier <= maxCoarseMultiplier, "protection.coarse_multiplier", "Early IP budget multiplier is out of range.", "Enter a whole number between 1 and 100.")
	v.Require(p.TrackerCapacity >= 1 && p.TrackerCapacity <= maxTrackerCapacity, "protection.tracker_capacity", "Tracked identity capacity is out of range.", "Enter a whole number between 1 and 1000000.")
	v.Require(p.IdleTTL >= time.Second && p.IdleTTL <= 24*time.Hour, "protection.idle_ttl", "Idle identity retention is out of range.", "Enter 1000 to 86400000 milliseconds (1 second to 24 hours).")
	for scope, rate := range p.rateFields() {
		v.Require(!math.IsNaN(rate.PerMinute) && !math.IsInf(rate.PerMinute, 0) && rate.PerMinute >= minRate && rate.PerMinute <= maxRate, "protection.limits."+scope+".per_minute", "Requests per minute are out of range.", "Enter a number between 0.01 and 1000000; fractional rates are supported.")
		v.Require(rate.Burst >= 1 && rate.Burst <= maxBurst, "protection.limits."+scope+".burst", "Burst requests are out of range.", "Enter a whole number between 1 and 100000.")
	}
	v.Add(p.PoW.validate(unavailable))
	return validateFields(v)
}

func (pow ProofOfWork) validate(unavailable string) error {
	var v settings.Validation
	for key, cost := range map[string]int{"create_cost": pow.CreateCost, "export_cost": pow.ExportCost} {
		v.Require(cost >= 1 && cost <= maxProofCost, "protection.pow."+key, "Verification work factor is out of range.", "Enter a whole number between 1 and 1000000.")
	}
	v.Require(pow.TTL >= time.Second && pow.TTL <= maxProofTTL, "protection.pow.ttl", "Verification lifetime is out of range.", "Enter 1000 to 600000 milliseconds (1 second to 10 minutes).")
	v.Require(pow.MaxConcurrent >= 1 && pow.MaxConcurrent <= maxProofConcurrency, "protection.pow.max_concurrent", "Concurrent server verifications are out of range.", "Enter a whole number between 1 and 128.")
	for field, enabled := range map[string]bool{"create_enabled": pow.CreateEnabled, "export_enabled": pow.ExportEnabled} {
		if unavailable != "" {
			v.Require(!enabled, "protection.pow."+field, unavailable, ProofOfWorkHTTPSHint)
		} else {
			v.Require(!enabled || strings.TrimSpace(pow.Secret) != "", "protection.pow."+field, "Verification cannot be enabled because the server has no verification secret.", "Set protection.pow.secret_file in the server configuration, restart the backend, then enable verification again.")
		}
	}
	return validateFields(v)
}

func protectionDefaults(values map[string]any) {
	p := DefaultProtection()
	for key, ptr := range p.fields() {
		values["protection."+key] = reflect.ValueOf(ptr).Elem().Interface()
	}
	values["runtime_config.refresh_interval"] = defaultRefreshInterval
	values["runtime_config.refresh_timeout"] = defaultRefreshTimeout
}
