package settings

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestExecutionPolicy(t *testing.T) {
	defaults := DefaultExecutionPolicy()
	if err := defaults.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ExecutionPolicy){
		"unknown":   func(p *ExecutionPolicy) { p.AllowedLanguages = []string{"plaintext"} },
		"duplicate": func(p *ExecutionPolicy) { p.AllowedLanguages = []string{"python", "python"} },
		"timeout":   func(p *ExecutionPolicy) { p.ExecutionTimeout = 0 },
		"load":      func(p *ExecutionPolicy) { p.RuntimeLoadTimeout = 0 },
		"interval":  func(p *ExecutionPolicy) { p.MinRunInterval = -time.Second },
		"output":    func(p *ExecutionPolicy) { p.MaxOutputBytes = 0 },
		"slots":     func(p *ExecutionPolicy) { p.MaxConcurrentRuns = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			policy := defaults
			change(&policy)
			if err := policy.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("invalid policy accepted: %v", err)
			}
		})
	}
	defaults.EnabledByDefault = true
	defaults.MinRunInterval = 0
	empty := defaults.ForLanguages([]string{"plaintext"})
	if empty.EnabledByDefault || empty.AllowedLanguages == nil || len(empty.AllowedLanguages) != 0 || empty.Validate() != nil {
		t.Fatalf("unexpected empty-language snapshot: %+v", empty)
	}
	snapshot := defaults.ForLanguages([]string{"python"})
	if !snapshot.EnabledByDefault || !slices.Equal(snapshot.AllowedLanguages, []string{"python"}) {
		t.Fatalf("unexpected Python snapshot: %+v", snapshot)
	}
	snapshot.AllowedLanguages[0] = "go"
	if !slices.Equal(defaults.AllowedLanguages, []string{"go", "python"}) {
		t.Fatal("snapshot mutated defaults")
	}
	projected := ProjectPolicy(Policy{CodeExecution: &empty}, false)["code_execution"].(executionProjection)
	if projected.ExecutionTimeout != 5000 || projected.RuntimeLoadTimeout != 60000 ||
		projected.MinRunInterval != 0 || projected.AllowedLanguages == nil {
		t.Fatalf("unexpected projection: %+v", projected)
	}
	var legacy Policy
	if err := json.Unmarshal([]byte(`{"PolicyID":"legacy"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if _, ok := ProjectPolicy(legacy, true)["code_execution"]; ok {
		t.Fatal("projected code execution for legacy room")
	}
}
