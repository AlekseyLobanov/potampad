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

func TestPreloadPolicy(t *testing.T) {
	for _, raw := range []string{`{"preload_mode":"fast","preload_timeout":300000000000,"preload_retries":2}`, `{"preload_mode":"lazy","preload_timeout":300000000000,"preload_retries":6}`, `{"preload_mode":"lazy","preload_timeout":0,"preload_retries":2}`, `{"preload_mode":"lazy","preload_timeout":901000000000,"preload_retries":2}`, `{"preload_mode":"lazy","preload_timeout":300000000000,"preload_retries":-1}`} {
		p := DefaultExecutionPolicy()
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if p.Validate() == nil {
			t.Errorf("accepted invalid preparation policy %s", raw)
		}
	}
	for _, mode := range []string{"lazy", "parallel", "before_join"} {
		p := DefaultExecutionPolicy()
		raw := `{"preload_mode":"` + mode + `","preload_timeout":900000000000,"preload_retries":0}`
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(ProjectPolicy(Policy{CodeExecution: &p}, false))
		if err != nil {
			t.Fatal(err)
		}
		var projected struct {
			Execution struct {
				Mode    string `json:"preload_mode"`
				Timeout int64  `json:"preload_timeout_ms"`
				Retries int    `json:"preload_retries"`
			} `json:"code_execution"`
		}
		if err := json.Unmarshal(b, &projected); err != nil {
			t.Fatal(err)
		}
		if projected.Execution.Mode != mode || projected.Execution.Timeout != (15*time.Minute).Milliseconds() || projected.Execution.Retries != 0 {
			t.Fatalf("preload projection lost values: %s", b)
		}
	}
}

func TestPreloadLegacySnapshot(t *testing.T) {
	var p ExecutionPolicy
	if err := json.Unmarshal([]byte(`{"execution_timeout":5000000000,"runtime_load_timeout":60000000000,"max_output_bytes":65536,"max_concurrent_runs":1}`), &p); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(ProjectPolicy(Policy{CodeExecution: &p}, false))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Execution struct {
			Mode    string `json:"preload_mode"`
			Timeout int64  `json:"preload_timeout_ms"`
			Retries int    `json:"preload_retries"`
		} `json:"code_execution"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Execution.Mode != "lazy" || got.Execution.Timeout != 300000 || got.Execution.Retries != 2 {
		t.Fatalf("legacy preparation defaults: %s", b)
	}
}
