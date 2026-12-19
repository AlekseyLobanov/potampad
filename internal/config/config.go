package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
)

var errInvalidConfig = errors.New("invalid configuration")

// Config is resolved once at process startup. No service reads Viper directly.
type Config struct {
	Server       Server       `mapstructure:"server"`
	Database     Database     `mapstructure:"database"`
	Logging      Logging      `mapstructure:"logging"`
	Alias        Alias        `mapstructure:"alias"`
	Reviewer     Reviewer     `mapstructure:"reviewer"`
	RoomDefaults RoomDefaults `mapstructure:"room_defaults"`
	Metrics      Metrics      `mapstructure:"metrics"`
}
type Server struct {
	Listen    string `mapstructure:"listen"`
	PublicURL string `mapstructure:"public_url"`
}
type Database struct {
	Driver      string `mapstructure:"driver"`
	SQLitePath  string `mapstructure:"sqlite_path"`
	DSNFile     string `mapstructure:"dsn_file"`
	DSN         string `mapstructure:"-"            json:"-"`
	AutoMigrate bool   `mapstructure:"auto_migrate"`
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
type RoomDefaults struct {
	PolicyID               string    `mapstructure:"policy_id"`
	DefaultLanguage        string    `mapstructure:"default_language"`
	AllowedLanguages       []string  `mapstructure:"allowed_languages"`
	MaxParticipants        int       `mapstructure:"max_participants"`
	MaxDocumentBytes       int       `mapstructure:"max_document_bytes"`
	MaxSelectionsPerClient int       `mapstructure:"max_selections_per_client"`
	Sync                   Sync      `mapstructure:"sync"`
	History                History   `mapstructure:"history"`
	Presence               Presence  `mapstructure:"presence"`
	Analytics              Analytics `mapstructure:"analytics"`
}
type Sync struct {
	BatchInterval   time.Duration `mapstructure:"batch_interval"`
	MaxBatchUpdates int           `mapstructure:"max_batch_updates"`
	MaxBatchBytes   int           `mapstructure:"max_batch_bytes"`
	PendingWarning  time.Duration `mapstructure:"pending_warning"`
}
type History struct {
	SnapshotEveryRevisions int `mapstructure:"snapshot_every_revisions"`
}
type Presence struct {
	UpdateInterval    time.Duration `mapstructure:"update_interval"`
	HeartbeatInterval time.Duration `mapstructure:"heartbeat_interval"`
	TTL               time.Duration `mapstructure:"ttl"`
}
type Analytics struct {
	Version            string        `mapstructure:"version"`
	LargeAdditionChars int           `mapstructure:"large_addition_chars"`
	LargePasteChars    int           `mapstructure:"large_paste_chars"`
	RapidInputChars    int           `mapstructure:"rapid_input_chars"`
	RapidInputWindow   time.Duration `mapstructure:"rapid_input_window"`
	LargeDeletionRatio float64       `mapstructure:"large_deletion_ratio"`
	Inactivity         time.Duration `mapstructure:"inactivity"`
}
type Metrics struct {
	Enabled bool `mapstructure:"enabled"`
}

// Load implements defaults -> TOML -> environment. DSN is resolved separately.
func Load(path string) (Config, error) {
	v := viper.New()
	v.SetConfigType("toml")
	v.SetEnvPrefix("POTAMPAD")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	for key, value := range defaults() {
		v.SetDefault(key, value)
	}
	optional := path == ""
	if optional {
		path = "config.toml"
	}
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil && (!optional || !errors.Is(err, fs.ErrNotExist)) {
		return Config{}, fmt.Errorf("read TOML configuration: %w", errInvalidConfig)
	}
	var cfg Config
	// Do not echo decoder errors: unknown/malformed fields may contain secrets.
	if err := v.UnmarshalExact(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode TOML configuration: %w", errInvalidConfig)
	}
	dsn, err := resolveDSN(cfg.Database.DSNFile)
	if err != nil {
		return Config{}, err
	}
	cfg.Database.DSN = dsn
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func resolveDSN(file string) (string, error) {
	direct, hasDirect := os.LookupEnv("POTAMPAD_DATABASE_DSN")
	envFile, hasFile := os.LookupEnv("POTAMPAD_DATABASE_DSN_FILE")
	if hasDirect && hasFile {
		return "", fmt.Errorf("both DSN and DSN_FILE set in environment: %w", errInvalidConfig)
	}
	if hasDirect {
		return direct, nil
	}
	if hasFile {
		file = envFile
	}
	if file == "" {
		return "", nil
	}
	contents, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read database secret file: %w", err)
	}
	return strings.TrimRight(string(contents), "\r\n"), nil
}

func (cfg Config) validate() error {
	if cfg.Server.Listen == "" || len(cfg.Logging.Outputs) == 0 {
		return fmt.Errorf("server or logging: %w", errInvalidConfig)
	}
	switch cfg.Database.Driver {
	case "sqlite":
		if cfg.Database.SQLitePath == "" {
			return fmt.Errorf("sqlite path required: %w", errInvalidConfig)
		}
	case "postgres":
		if cfg.Database.DSN == "" {
			return fmt.Errorf("postgres DSN required: %w", errInvalidConfig)
		}
	default:
		return fmt.Errorf("unsupported database driver: %w", errInvalidConfig)
	}
	if cfg.Alias.WordCount < 1 || cfg.Alias.MinLength < 1 || cfg.Alias.MaxLength < cfg.Alias.MinLength || cfg.Alias.GenerationAttempts < 1 || cfg.Reviewer.SecretLength < minimumReviewerSecretLength {
		return fmt.Errorf("alias or reviewer limits: %w", errInvalidConfig)
	}
	return cfg.RoomDefaults.validate()
}

func (p RoomDefaults) validate() error {
	if p.MaxParticipants < 1 || p.MaxDocumentBytes < 1 || p.MaxSelectionsPerClient < 1 ||
		p.Sync.BatchInterval <= 0 || p.Sync.MaxBatchUpdates < 1 || p.Sync.MaxBatchBytes < 1 ||
		p.Sync.PendingWarning <= 0 || p.History.SnapshotEveryRevisions < 1 ||
		p.Presence.TTL <= p.Presence.HeartbeatInterval || p.Presence.UpdateInterval <= 0 || p.Presence.HeartbeatInterval <= 0 {
		return fmt.Errorf("room policy limits: %w", errInvalidConfig)
	}
	if !slices.Contains(p.AllowedLanguages, p.DefaultLanguage) {
		return fmt.Errorf("default language not allowed: %w", errInvalidConfig)
	}
	return p.validateAnalytics()
}

func (p RoomDefaults) validateAnalytics() error {
	if p.Analytics.RapidInputWindow <= 0 || p.Analytics.Inactivity <= 0 ||
		p.Analytics.LargeDeletionRatio <= 0 || p.Analytics.LargeDeletionRatio > 1 ||
		p.Analytics.LargeAdditionChars < 1 || p.Analytics.LargePasteChars < 1 || p.Analytics.RapidInputChars < 1 {
		return fmt.Errorf("analytics policy limits: %w", errInvalidConfig)
	}

	return nil
}

const (
	defaultAliasWordCount          = 3
	defaultAliasMinLength          = 3
	defaultAliasMaxLength          = 64
	defaultAliasGenerationAttempts = 10
	minimumReviewerSecretLength    = 20
	defaultMaxParticipants         = 32
	defaultMaxDocumentBytes        = 262144
	defaultMaxSelectionsPerClient  = 8
	defaultMaxBatchUpdates         = 64
	defaultMaxBatchBytes           = 1048576
	defaultSnapshotInterval        = 256
	defaultLargeAdditionChars      = 200
	defaultLargePasteChars         = 200
	defaultRapidInputChars         = 150
	defaultLargeDeletionRatio      = 0.3
)

func defaults() map[string]any {
	return map[string]any{
		"server.listen": "0.0.0.0:8080", "server.public_url": "http://localhost:8080",
		"logging.outputs": []map[string]string{{"format": "json", "level": "info", "path": "stderr"}},
		"database.driver": "sqlite", "database.sqlite_path": "./data/potampad.db", "database.dsn_file": "", "database.auto_migrate": false,
		"alias.allow_custom": true, "alias.wordlist_id": "en-common-v1", "alias.word_count": defaultAliasWordCount, "alias.min_length": defaultAliasMinLength, "alias.max_length": defaultAliasMaxLength, "alias.generation_attempts": defaultAliasGenerationAttempts,
		"reviewer.secret_length":  minimumReviewerSecretLength,
		"room_defaults.policy_id": "default-v1", "room_defaults.default_language": "python", "room_defaults.allowed_languages": []string{"plaintext", "python", "go", "cpp", "java", "javascript", "typescript", "sql", "json", "markdown"},
		"room_defaults.max_participants": defaultMaxParticipants, "room_defaults.max_document_bytes": defaultMaxDocumentBytes, "room_defaults.max_selections_per_client": defaultMaxSelectionsPerClient,
		"room_defaults.sync.batch_interval": "250ms", "room_defaults.sync.max_batch_updates": defaultMaxBatchUpdates, "room_defaults.sync.max_batch_bytes": defaultMaxBatchBytes, "room_defaults.sync.pending_warning": "2s",
		"room_defaults.history.snapshot_every_revisions": defaultSnapshotInterval,
		"room_defaults.presence.update_interval":         "100ms", "room_defaults.presence.heartbeat_interval": "15s", "room_defaults.presence.ttl": "45s",
		"room_defaults.analytics.version": "heuristics.v1", "room_defaults.analytics.large_addition_chars": defaultLargeAdditionChars, "room_defaults.analytics.large_paste_chars": defaultLargePasteChars, "room_defaults.analytics.rapid_input_chars": defaultRapidInputChars, "room_defaults.analytics.rapid_input_window": "3s", "room_defaults.analytics.large_deletion_ratio": defaultLargeDeletionRatio, "room_defaults.analytics.inactivity": "120s",
		"metrics.enabled": true,
	}
}
