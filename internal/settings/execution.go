package settings

import (
	"fmt"
	"slices"
	"time"
)

const (
	preloadLazy                 = "lazy"
	pythonLanguage              = "python"
	defaultExecutionTimeout     = 5 * time.Second
	defaultExecutionOutputBytes = 65536
	defaultPreloadTimeout       = 5 * time.Minute
	defaultPreloadRetries       = 2
	MaxPreloadTimeout           = 15 * time.Minute
	maxPreloadRetries           = 5
)

// ExecutionPolicy contains deployment defaults or the immutable snapshot for a
// room. The room's current enabled value is stored separately.
type ExecutionPolicy struct {
	PreloadMode        string        `json:"preload_mode"         mapstructure:"preload_mode"`
	PreloadTimeout     time.Duration `json:"preload_timeout"      mapstructure:"preload_timeout"`
	PreloadRetries     int           `json:"preload_retries"      mapstructure:"preload_retries"`
	EnabledByDefault   bool          `json:"enabled_by_default"   mapstructure:"enabled_by_default"`
	ReviewerCanToggle  bool          `json:"reviewer_can_toggle"  mapstructure:"reviewer_can_toggle"`
	AllowedLanguages   []string      `json:"allowed_languages"    mapstructure:"allowed_languages"`
	ExecutionTimeout   time.Duration `json:"execution_timeout"    mapstructure:"execution_timeout"`
	RuntimeLoadTimeout time.Duration `json:"runtime_load_timeout" mapstructure:"runtime_load_timeout"`
	MaxOutputBytes     int           `json:"max_output_bytes"     mapstructure:"max_output_bytes"`
	MinRunInterval     time.Duration `json:"min_run_interval"     mapstructure:"min_run_interval"`
	MaxConcurrentRuns  int           `json:"max_concurrent_runs"  mapstructure:"max_concurrent_runs"`
}

func DefaultExecutionPolicy() ExecutionPolicy {
	return ExecutionPolicy{
		PreloadMode: preloadLazy, PreloadTimeout: defaultPreloadTimeout, PreloadRetries: defaultPreloadRetries,
		ReviewerCanToggle:  true,
		AllowedLanguages:   []string{"go", pythonLanguage},
		ExecutionTimeout:   defaultExecutionTimeout,
		RuntimeLoadTimeout: time.Minute,
		MaxOutputBytes:     defaultExecutionOutputBytes,
		MinRunInterval:     time.Second,
		MaxConcurrentRuns:  1,
	}
}

func (p ExecutionPolicy) Validate() error {
	var v Validation
	v.Require(p.PreloadMode == preloadLazy || p.PreloadMode == "parallel" || p.PreloadMode == "before_join", "code_execution.preload_mode", "Environment preparation mode is unsupported.", "Choose lazy, parallel, or before_join.")
	v.Require(p.PreloadTimeout > 0 && p.PreloadTimeout <= MaxPreloadTimeout, "code_execution.preload_timeout", "Preparation timeout must be between 1 and 900000 milliseconds.", "Enter a timeout of at most 15 minutes.")
	v.Require(p.PreloadRetries >= 0 && p.PreloadRetries <= maxPreloadRetries, "code_execution.preload_retries", "Automatic retries must be between 0 and 5.", "Enter 0 to disable retries, or a whole number up to 5.")
	if err := v.Err(ErrInvalidPolicy); err != nil {
		return err
	}
	if p.ExecutionTimeout <= 0 || p.RuntimeLoadTimeout <= 0 || p.MinRunInterval < 0 ||
		p.MaxOutputBytes <= 0 || p.MaxConcurrentRuns != 1 {
		return fmt.Errorf("code execution limits: %w", ErrInvalidPolicy)
	}
	seen := make(map[string]bool, len(p.AllowedLanguages))
	for _, language := range p.AllowedLanguages {
		if (language != "go" && language != pythonLanguage) || seen[language] {
			return fmt.Errorf("unsupported or duplicate execution language: %w", ErrInvalidPolicy)
		}
		seen[language] = true
	}
	return nil
}

func (p ExecutionPolicy) ForLanguages(allowed []string) ExecutionPolicy {
	languages := make([]string, 0, len(p.AllowedLanguages))
	for _, language := range p.AllowedLanguages {
		if slices.Contains(allowed, language) {
			languages = append(languages, language)
		}
	}
	p.AllowedLanguages = languages
	p.EnabledByDefault = p.EnabledByDefault && len(languages) > 0
	return p
}

type executionProjection struct {
	PreloadMode        string   `json:"preload_mode"`
	PreloadTimeout     int64    `json:"preload_timeout_ms"`
	PreloadRetries     int      `json:"preload_retries"`
	EnabledByDefault   bool     `json:"enabled_by_default"`
	ReviewerCanToggle  bool     `json:"reviewer_can_toggle"`
	AllowedLanguages   []string `json:"allowed_languages"`
	ExecutionTimeout   int64    `json:"execution_timeout_ms"`
	RuntimeLoadTimeout int64    `json:"runtime_load_timeout_ms"`
	MaxOutputBytes     int      `json:"max_output_bytes"`
	MinRunInterval     int64    `json:"min_run_interval_ms"`
	MaxConcurrentRuns  int      `json:"max_concurrent_runs"`
}

func (p ExecutionPolicy) project() executionProjection {
	// Snapshots written before preparation policy always retain lazy behavior.
	if p.PreloadMode == "" {
		p.PreloadMode = preloadLazy
		p.PreloadTimeout = defaultPreloadTimeout
		p.PreloadRetries = defaultPreloadRetries
	}
	return executionProjection{
		PreloadMode: p.PreloadMode, PreloadTimeout: p.PreloadTimeout.Milliseconds(), PreloadRetries: p.PreloadRetries,
		EnabledByDefault:   p.EnabledByDefault,
		ReviewerCanToggle:  p.ReviewerCanToggle,
		AllowedLanguages:   append([]string{}, p.AllowedLanguages...),
		ExecutionTimeout:   p.ExecutionTimeout.Milliseconds(),
		RuntimeLoadTimeout: p.RuntimeLoadTimeout.Milliseconds(),
		MaxOutputBytes:     p.MaxOutputBytes,
		MinRunInterval:     p.MinRunInterval.Milliseconds(),
		MaxConcurrentRuns:  p.MaxConcurrentRuns,
	}
}
