package settings

import (
	"fmt"
	"slices"
	"time"
)

const (
	pythonLanguage              = "python"
	defaultExecutionTimeout     = 5 * time.Second
	defaultExecutionOutputBytes = 65536
)

// ExecutionPolicy contains deployment defaults or the immutable snapshot for a
// room. The room's current enabled value is stored separately.
type ExecutionPolicy struct {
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
	return executionProjection{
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
