package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/dustin/go-humanize"
	"github.com/spf13/viper"
)

var errInvalidConfig = errors.New("invalid configuration")

// Config contains startup-only deployment settings and the defaults for new rooms.
type Config struct {
	HistorySigning         HistorySigning `mapstructure:"history_signing" json:"-"`
	historySigner          *export.Signer
	AnalyticsCache         AnalyticsCache           `mapstructure:"analytics_cache"`
	Protection             Protection               `mapstructure:"protection"`
	RuntimeConfig          RuntimeConfig            `mapstructure:"runtime_config"`
	ContextTrackingEnabled bool                     `mapstructure:"context_tracking_enabled" json:"-"`
	Archive                Archive                  `mapstructure:"archive"`
	CodeExecution          settings.ExecutionPolicy `mapstructure:"code_execution"`
	Server                 Server                   `mapstructure:"server"`
	Database               Database                 `mapstructure:"database"                 json:"-"`
	Logging                Logging                  `mapstructure:"logging"`
	Admin                  Admin                    `mapstructure:"admin"                    json:"-"`
	Creation               Creation                 `mapstructure:"creation"`
	Alias                  Alias                    `mapstructure:"alias"`
	Reviewer               Reviewer                 `mapstructure:"reviewer"`
	RoomDefaults           settings.Policy          `mapstructure:"room_defaults"`
	Metrics                Metrics                  `mapstructure:"metrics"`
	sources                map[string]string
}

// Archive controls snapshot encoding and bounded compaction of closed rooms.
type Archive struct {
	ActiveSnapshots   bool          `mapstructure:"active_snapshots"`
	Snapshots         bool          `mapstructure:"snapshots"`
	Events            bool          `mapstructure:"events"`
	Interval          time.Duration `mapstructure:"interval"`
	Timeout           time.Duration `mapstructure:"timeout"`
	StepsPerSweep     int           `mapstructure:"steps_per_sweep"`
	BlockBytes        int           `mapstructure:"block_bytes"`
	BlockEvents       int           `mapstructure:"block_events"`
	SnapshotMinBytes  int           `mapstructure:"snapshot_min_bytes"`
	MinSavingsPercent int           `mapstructure:"min_savings_percent"`
}

func (a Archive) ClosedEnabled() bool { return a.Snapshots || a.Events }

const defaultArchiveTimeout = 20 * time.Second

func (a Archive) validate() error {
	if a.Interval <= 0 || a.Timeout <= 0 || a.StepsPerSweep < 1 || a.StepsPerSweep > 1024 ||
		a.BlockBytes < 1024 || a.BlockBytes > 262144 || a.BlockEvents < 1 || a.BlockEvents > 256 ||
		a.SnapshotMinBytes < 1 || a.SnapshotMinBytes > 262144 || a.MinSavingsPercent < 1 || a.MinSavingsPercent > 99 {
		return fmt.Errorf("archive limits: %w", errInvalidConfig)
	}
	return nil
}

// HistorySigning configures installation-wide export signing and old trusted keys.
type HistorySigning struct {
	Enabled               bool     `mapstructure:"enabled"`
	PrivateKeyFile        string   `mapstructure:"private_key_file"`
	TrustedPublicKeyFiles []string `mapstructure:"trusted_public_key_files"`
}

// HistorySigner is resolved and validated once by Load.
func (cfg Config) HistorySigner() *export.Signer { return cfg.historySigner }

func (h HistorySigning) load() (*export.Signer, error) {
	if h.Enabled != (h.PrivateKeyFile != "") {
		return nil, fmt.Errorf("history_signing.enabled requires a private_key_file and vice versa: %w", errInvalidConfig)
	}
	if !h.Enabled && len(h.TrustedPublicKeyFiles) == 0 {
		return nil, nil
	}
	signer, err := export.NewSigner(h.PrivateKeyFile, h.TrustedPublicKeyFiles)
	if err != nil {
		return nil, fmt.Errorf("load history signing keys: %w", err)
	}
	return signer, nil
}

type Server struct {
	ReadinessVerbose  bool     `mapstructure:"readiness_verbose"`
	Listen            string   `mapstructure:"listen"`
	PublicURL         string   `mapstructure:"public_url"`
	AllowInsecureHTTP bool     `mapstructure:"allow_insecure_http"`
	TrustedProxies    []string `mapstructure:"trusted_proxies"`
}

const DefaultPostgresMaxConnections = 24

type Database struct {
	PostgresMaxConnections int    `mapstructure:"postgres_max_connections"`
	Driver                 string `mapstructure:"driver"`
	SQLitePath             string `mapstructure:"sqlite_path"`
	DSNFile                string `mapstructure:"dsn_file"                 json:"-"`
	DSN                    string `mapstructure:"dsn"                      json:"-"`
	AutoMigrate            bool   `mapstructure:"auto_migrate"`
}
type Logging struct {
	Outputs []Output `mapstructure:"outputs"`
}
type Output struct {
	Format string `mapstructure:"format"`
	Level  string `mapstructure:"level"`
	Path   string `mapstructure:"path"`
}
type Alias struct {
	AllowCustom        bool   `mapstructure:"allow_custom"        json:"allow_custom"`
	WordlistID         string `mapstructure:"wordlist_id"         json:"wordlist_id"`
	WordCount          int    `mapstructure:"word_count"          json:"word_count"`
	MinLength          int    `mapstructure:"min_length"          json:"min_length"`
	MaxLength          int    `mapstructure:"max_length"          json:"max_length"`
	GenerationAttempts int    `mapstructure:"generation_attempts" json:"-"`
}
type Reviewer struct {
	SecretLength int `mapstructure:"secret_length"`
}
type Admin struct {
	Token     string `mapstructure:"token"      json:"-"`
	TokenFile string `mapstructure:"token_file" json:"-"`
}

type Creation struct {
	PublicCreationEnabled bool `mapstructure:"public_creation_enabled" json:"public_creation_enabled"`
}

type Metrics struct {
	Enabled bool              `mapstructure:"enabled"`
	Path    string            `mapstructure:"path"`
	History MetricsHistory    `mapstructure:"history"`
	Sources map[string]string `mapstructure:"-"`
}

// MetricsHistory controls the in-process history retention, independently of scraping.
type MetricsHistory struct {
	Enabled        bool          `mapstructure:"enabled"`
	SampleInterval time.Duration `mapstructure:"sample_interval"`
	Retention      time.Duration `mapstructure:"retention"`
	MaxMemory      string        `mapstructure:"max_memory"`
	MaxMemoryBytes int           `mapstructure:"-"`
}

const (
	defaultMetricsInterval  = 5 * time.Second
	defaultMetricsRetention = 6 * time.Hour
	defaultMetricsMemory    = "3MB"
	maxMetricsInterval      = 5 * time.Minute
)

func (h *MetricsHistory) validate() error {
	if h.SampleInterval < time.Second || h.SampleInterval > maxMetricsInterval || h.Retention < 2*h.SampleInterval {
		return fmt.Errorf("metrics.history: sample_interval must be 1s to 5m and retention at least two intervals: %w", errInvalidConfig)
	}
	size, err := humanize.ParseBytes(strings.TrimSpace(h.MaxMemory))
	if err != nil || size == 0 || size > math.MaxInt {
		return fmt.Errorf("metrics.history.max_memory must be a positive byte size: %w", errInvalidConfig)
	}
	h.MaxMemoryBytes = int(size)
	return nil
}

const DefaultMetricsPath = "/metrics"

func (m Metrics) Endpoint() string {
	if m.Path == "" {
		return DefaultMetricsPath
	}
	return m.Path
}

const (
	creationKey       = "creation.public_creation_enabled"
	reviewerLengthKey = "reviewer.secret_length"
	preloadModeKey    = "code_execution.preload_mode"
	preloadTimeoutKey = "code_execution.preload_timeout"
	preloadRetriesKey = "code_execution.preload_retries"
)

const (
	sourceDefault = "default"
	sourceEnv     = "environment"
	sourceTOML    = "toml"
	sourceAdmin   = "admin"
)

// Load resolves each explicitly set TOML field before its environment fallback.
func Load(path string) (Config, error) {
	v := viper.New()
	v.SetConfigType("toml")
	optional := path == ""
	if optional {
		path = "config.toml"
	}
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil && (!optional || !errors.Is(err, fs.ErrNotExist)) {
		return Config{}, fmt.Errorf("read TOML configuration: %w", errInvalidConfig)
	}
	sources, err := loadFields(v, defaults())
	if err != nil {
		return Config{}, err
	}
	dsn, err := resolveSecret(v, "database.dsn")
	if err != nil {
		return Config{}, err
	}
	adminToken, err := resolveSecret(v, "admin.token")
	if err != nil {
		return Config{}, err
	}

	powSecret, err := resolveSecret(v, "protection.pow.secret")
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	// Unknown or malformed fields may contain secrets. Report the configuration
	// error without emitting decoder values.
	if err := v.UnmarshalExact(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode TOML configuration: %w", errInvalidConfig)
	}
	cfg.Database.DSN = dsn
	cfg.Admin.Token = adminToken
	cfg.Protection.PoW.Secret = powSecret
	if err := cfg.AnalyticsCache.validate(); err != nil {
		return Config{}, err
	}
	if err := cfg.Metrics.History.validate(); err != nil {
		return Config{}, err
	}
	if cfg.RuntimeConfig.RefreshInterval < time.Second || cfg.RuntimeConfig.RefreshInterval > time.Hour || cfg.RuntimeConfig.RefreshTimeout < time.Millisecond || cfg.RuntimeConfig.RefreshTimeout > time.Minute {
		return Config{}, fmt.Errorf("runtime settings schedule: %w", errInvalidConfig)
	}
	cfg.sources = sources
	cfg.Metrics.Sources = metricsSources(sources)
	if cfg.RoomDefaults.SessionTTL == 0 && sources["room_defaults.session_ttl"] != sourceDefault {
		return Config{}, fmt.Errorf("session lifetime must be positive: %w", errInvalidConfig)
	}
	cfg.RoomDefaults.ContextTrackingEnabled = cfg.ContextTrackingEnabled
	cfg.RoomDefaults.SchemaVersion = settings.SchemaVersion
	cfg.RoomDefaults.ReviewerSecretLength = cfg.Reviewer.SecretLength
	cfg.RoomDefaults.CodeExecution = &cfg.CodeExecution
	if err := cfg.validateRuntime(); err != nil {
		return Config{}, err
	}
	resolved, err := cfg.ResolveSettings(nil)
	if err != nil {
		return Config{}, err
	}
	cfg.RoomDefaults = resolved.RoomDefaults
	return cfg, nil
}

// EditableSettings exposes only room defaults and creation settings. Sources
// are keyed by dotted TOML paths.
type EditableSettings struct {
	ContextTrackingEnabled bool                `json:"context_tracking_enabled"`
	Protection             Protection          `json:"protection"`
	ProofOfWorkUnavailable string              `json:"proof_of_work_unavailable,omitempty"`
	CodeExecution          PreparationSettings `json:"code_execution"`
	RoomDefaults           settings.Policy     `json:"room_defaults"`
	Reviewer               Reviewer            `json:"reviewer"`
	Creation               Creation            `json:"creation"`
	Sources                map[string]string   `json:"sources"`
}

// PreparationSettings is the editable subset of deployment execution settings.
type PreparationSettings struct {
	PreloadMode    string        `json:"preload_mode"`
	PreloadTimeout time.Duration `json:"preload_timeout"`
	PreloadRetries int           `json:"preload_retries"`
}

// ResolveSettings applies the overrides already read by the caller. A reset
// is represented by null or an absent key.
func (cfg Config) ResolveSettings(overrides settings.Overrides) (EditableSettings, error) {
	execution := cfg.CodeExecution
	if cfg.RoomDefaults.CodeExecution != nil {
		execution = *cfg.RoomDefaults.CodeExecution
	}
	result := EditableSettings{ContextTrackingEnabled: cfg.ContextTrackingEnabled, Protection: cfg.Protection, ProofOfWorkUnavailable: cfg.Server.proofOfWorkUnavailable(), Creation: cfg.Creation, Reviewer: cfg.Reviewer, Sources: make(map[string]string, len(cfg.sources)), CodeExecution: PreparationSettings{
		PreloadMode: execution.PreloadMode, PreloadTimeout: execution.PreloadTimeout, PreloadRetries: execution.PreloadRetries,
	}}
	for key, source := range cfg.sources {
		if key == "context_tracking_enabled" || strings.HasPrefix(key, "protection.") || key == creationKey || key == reviewerLengthKey || strings.HasPrefix(key, "room_defaults.") || strings.HasPrefix(key, "code_execution.") {
			result.Sources[key] = source
		}
	}
	roomOverrides := make(settings.Overrides, len(overrides))
	for key, value := range overrides {
		dst := result.editableField(key)
		if dst == nil {
			roomOverrides[key] = value
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		if dst != nil {
			if err := decodeEditable(value, dst); err != nil {
				return EditableSettings{}, fmt.Errorf("decode setting: %w", settings.Invalid(key, "The value has the wrong type or is out of range.", "Use the expected field type; durations must be positive whole milliseconds.", errInvalidConfig))
			}
		}
		result.Sources[key] = sourceAdmin
	}
	var validation settings.Validation
	validation.Add(cfg.validateEditable(result))
	base := cfg.RoomDefaults
	base.ContextTrackingEnabled = result.ContextTrackingEnabled
	base.ReviewerSecretLength = result.Reviewer.SecretLength
	if base.CodeExecution != nil {
		execution.PreloadMode = result.CodeExecution.PreloadMode
		execution.PreloadTimeout = result.CodeExecution.PreloadTimeout
		execution.PreloadRetries = result.CodeExecution.PreloadRetries
		base.CodeExecution = &execution
	}
	policy, err := settings.Resolve(base, roomOverrides)
	validation.Add(err)
	if err := validateFields(validation); err != nil {
		return EditableSettings{}, err
	}
	result.RoomDefaults = policy
	return result, nil
}

func (s *EditableSettings) editableField(key string) any {
	if strings.HasPrefix(key, "protection.") {
		return s.Protection.field(key)
	}
	switch key {
	case "context_tracking_enabled":
		return &s.ContextTrackingEnabled
	case creationKey:
		return &s.Creation.PublicCreationEnabled
	case reviewerLengthKey:
		return &s.Reviewer.SecretLength
	case preloadModeKey:
		return &s.CodeExecution.PreloadMode
	case preloadTimeoutKey:
		return &s.CodeExecution.PreloadTimeout
	case preloadRetriesKey:
		return &s.CodeExecution.PreloadRetries
	default:
		return nil
	}
}

func decodeEditable(raw json.RawMessage, dst any) error {
	if duration, ok := dst.(*time.Duration); ok {
		var ms int64
		if err := json.Unmarshal(raw, &ms); err != nil {
			return fmt.Errorf("decode milliseconds: %w", err)
		}
		if ms <= 0 || ms > math.MaxInt64/int64(time.Millisecond) {
			return errInvalidConfig
		}
		*duration = time.Duration(ms) * time.Millisecond
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("decode editable field: %w", err)
	}
	return nil
}

func (cfg *Config) validateRuntime() error {
	if cfg.Server.Listen == "" || len(cfg.Logging.Outputs) == 0 {
		return fmt.Errorf("server or logging: %w", errInvalidConfig)
	}
	if err := validatePublicURL(cfg.Server.PublicURL, cfg.Server.AllowInsecureHTTP); err != nil {
		return err
	}
	for _, proxy := range cfg.Server.TrustedProxies {
		if _, err := netip.ParseAddr(proxy); err == nil {
			continue
		}
		if _, err := netip.ParsePrefix(proxy); err != nil {
			return fmt.Errorf("invalid trusted proxy address or CIDR: %w", errInvalidConfig)
		}
	}
	if !validMetricsPath(cfg.Metrics.Path) {
		return fmt.Errorf("metrics.path must be a static path outside API, health and UI routes: %w", errInvalidConfig)
	}
	if err := cfg.Archive.validate(); err != nil {
		return err
	}
	switch cfg.Database.Driver {
	case "sqlite":
		if cfg.Database.SQLitePath == "" {
			return fmt.Errorf("sqlite path required: %w", errInvalidConfig)
		}
	case "postgres":
		if cfg.Database.PostgresMaxConnections < 1 {
			return fmt.Errorf("positive PostgreSQL connection limit required: %w", errInvalidConfig)
		}
		if strings.TrimSpace(cfg.Database.DSN) == "" {
			return fmt.Errorf("postgres DSN required: %w", errInvalidConfig)
		}
	default:
		return fmt.Errorf("unsupported database driver: %w", errInvalidConfig)
	}
	if cfg.Alias.GenerationAttempts < 1 || cfg.Reviewer.SecretLength < access.MinReviewerLength || cfg.Reviewer.SecretLength > access.MaxReviewerLength {
		return fmt.Errorf("alias generation or reviewer limits: %w", errInvalidConfig)
	}
	if _, err := alias.NewGenerator(alias.Rules{
		WordlistID: cfg.Alias.WordlistID, WordCount: cfg.Alias.WordCount,
		MinLength: cfg.Alias.MinLength, MaxLength: cfg.Alias.MaxLength,
	}); err != nil {
		return fmt.Errorf("alias configuration: %w", err)
	}
	signer, err := cfg.HistorySigning.load()
	if err != nil {
		return fmt.Errorf("load history signing configuration: %w", err)
	}
	cfg.historySigner = signer
	return nil
}

func validMetricsPath(value string) bool {
	if !strings.HasPrefix(value, "/") || value == "/" || path.Clean(value) != value {
		return false
	}
	for _, ch := range value {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', strings.ContainsRune("/-._~", ch):
		default:
			return false
		}
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(value, "/"), "/")
	switch first {
	case "api", "healthz", "readyz", "admin", "r", "room", "assets", "index.html", "history", "history-viewer.html":
		return false
	default:
		return true
	}
}

func validatePublicURL(raw string, allowInsecureHTTP bool) error {
	origin, err := url.Parse(raw)
	if err != nil || origin.Hostname() == "" || origin.User != nil ||
		(origin.Scheme != "http" && origin.Scheme != "https") || origin.RawQuery != "" ||
		origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") {
		return fmt.Errorf("public URL must be an HTTP origin: %w", errInvalidConfig)
	}
	if remoteHTTP(origin) && !allowInsecureHTTP {
		return fmt.Errorf("public URL requires HTTPS outside localhost: %w", errInvalidConfig)
	}
	return nil
}

func remoteHTTP(origin *url.URL) bool {
	if origin == nil || origin.Scheme != "http" {
		return false
	}
	host := origin.Hostname()
	ip, _ := netip.ParseAddr(host)
	return !strings.EqualFold(host, "localhost") && !ip.IsLoopback()
}

func (s Server) proofOfWorkUnavailable() string {
	origin, _ := url.Parse(s.PublicURL)
	if remoteHTTP(origin) {
		return ProofOfWorkHTTPSMessage
	}
	return ""
}

const (
	defaultAliasWordCount          = 3
	defaultAliasMinLength          = 3
	defaultAliasMaxLength          = 64
	defaultAliasGenerationAttempts = 10
)

func defaults() map[string]any {
	values := settings.DefaultValues()
	protectionDefaults(values)
	values["context_tracking_enabled"] = false
	execution := settings.DefaultExecutionPolicy()
	values[preloadModeKey] = execution.PreloadMode
	values[preloadTimeoutKey] = execution.PreloadTimeout
	values[preloadRetriesKey] = execution.PreloadRetries
	values["code_execution.enabled_by_default"] = execution.EnabledByDefault
	values["code_execution.reviewer_can_toggle"] = execution.ReviewerCanToggle
	values["code_execution.allowed_languages"] = execution.AllowedLanguages
	values["code_execution.execution_timeout"] = execution.ExecutionTimeout
	values["code_execution.runtime_load_timeout"] = execution.RuntimeLoadTimeout
	values["code_execution.max_output_bytes"] = execution.MaxOutputBytes
	values["code_execution.min_run_interval"] = execution.MinRunInterval
	values["code_execution.max_concurrent_runs"] = execution.MaxConcurrentRuns
	values["server.readiness_verbose"] = false
	values["server.listen"] = "0.0.0.0:8080"
	values["server.public_url"] = "http://localhost:8080"
	values["server.allow_insecure_http"] = false
	values["server.trusted_proxies"] = []string{}
	values["logging.outputs"] = []Output{{Format: "json", Level: "info", Path: "stderr"}}
	values["archive.active_snapshots"] = false
	values["archive.snapshots"] = false
	values["archive.events"] = false
	values["archive.interval"] = time.Minute
	values["archive.timeout"] = defaultArchiveTimeout
	values["archive.steps_per_sweep"] = 32
	values["archive.block_bytes"] = 32768
	values["archive.block_events"] = 128
	values["archive.snapshot_min_bytes"] = 4096
	values["archive.min_savings_percent"] = 15
	values["database.driver"] = "sqlite"
	values["database.sqlite_path"] = "./data/potampad.db"
	values["database.auto_migrate"] = false
	values["database.postgres_max_connections"] = DefaultPostgresMaxConnections
	values["alias.allow_custom"] = true
	values["alias.wordlist_id"] = "en-common-v1"
	values["alias.word_count"] = defaultAliasWordCount
	values["alias.min_length"] = defaultAliasMinLength
	values["alias.max_length"] = defaultAliasMaxLength
	values["alias.generation_attempts"] = defaultAliasGenerationAttempts
	values[reviewerLengthKey] = access.MinReviewerLength
	values["analytics_cache.enabled"] = true
	values["analytics_cache.max_memory"] = "10Mb"
	values["analytics_cache.idle_ttl"] = defaultAnalyticsIdleTTL
	values["analytics_cache.overview_ttl"] = defaultAnalyticsOverviewTTL
	values["metrics.enabled"] = true
	values["metrics.path"] = DefaultMetricsPath
	values["metrics.history.enabled"] = true
	values["metrics.history.sample_interval"] = defaultMetricsInterval
	values["metrics.history.retention"] = defaultMetricsRetention
	values["metrics.history.max_memory"] = defaultMetricsMemory
	values["history_signing.enabled"] = false
	values["history_signing.private_key_file"] = ""
	values["history_signing.trusted_public_key_files"] = []string{}
	values[creationKey] = true
	return values
}

func (cfg Config) validateEditable(result EditableSettings) error {
	var v settings.Validation
	v.Require(result.Creation.PublicCreationEnabled || strings.TrimSpace(cfg.Admin.Token) != "", creationKey, "Disabling public creation requires an administrator token.", "Configure admin.token_file on the server and restart before disabling public room creation.")
	v.Require(result.Reviewer.SecretLength >= access.MinReviewerLength && result.Reviewer.SecretLength <= access.MaxReviewerLength, reviewerLengthKey, "Reviewer secret length is out of range.", fmt.Sprintf("Enter a whole number between %d and %d.", access.MinReviewerLength, access.MaxReviewerLength))
	v.Add(result.Protection.validate(result.ProofOfWorkUnavailable))
	return validateFields(v)
}

func validateFields(v settings.Validation) error {
	if err := v.Err(errInvalidConfig); err != nil {
		return fmt.Errorf("validate settings: %w", err)
	}
	return nil
}
