package settings

import (
	"errors"
	"testing"
)

func TestValidationCollectsSafeIssues(t *testing.T) {
	cause := errors.New("underlying validation")
	var v Validation
	v.Require(true, "valid", "", "")
	if v.Err(cause) != nil {
		t.Fatal("valid fields failed")
	}
	v.Require(false, "z", "Problem", "Fix it")
	v.Add(Invalid("a", "Other problem", "Use a valid value", cause))
	v.Add(nil)
	err := v.Err(cause)
	invalid, ok := errors.AsType[*ValidationError](err)
	if !ok || !errors.Is(err, cause) || len(invalid.Issues) != 2 || invalid.Issues[0].Field != "a" {
		t.Fatalf("invalid collection: %v", err)
	}
	if v[0].Field != "z" || err.Error() != "a: Other problem; z: Problem" {
		t.Fatal("collection mutated or message unstable")
	}
	v.Add(errors.New("private internal detail"))
	invalid, ok = errors.AsType[*ValidationError](v.Err(cause))
	if !ok || len(invalid.Issues) != 3 || invalid.Issues[1].Field != "settings" {
		t.Fatal("missing safe fallback")
	}
}
