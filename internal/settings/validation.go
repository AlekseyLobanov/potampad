package settings

import (
	"errors"
	"slices"
	"strings"
)

// ValidationIssue is safe to show to an administrator. It never contains an
// attempted value, credential, or internal exception text.
type ValidationIssue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

// ValidationError preserves field-level recovery guidance across service layers.
type ValidationError struct {
	Issues []ValidationIssue
	Cause  error
}

func (e *ValidationError) Error() string {
	messages := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		messages = append(messages, issue.Field+": "+issue.Message)
	}
	return strings.Join(messages, "; ")
}

func (e *ValidationError) Unwrap() error { return e.Cause }

// Validation collects independent problems so a form can show them together.
type Validation []ValidationIssue

func (v *Validation) Require(valid bool, field, message, hint string) {
	if !valid {
		*v = append(*v, ValidationIssue{Field: field, Message: message, Hint: hint})
	}
}

func (v *Validation) Add(err error) {
	if invalid, ok := errors.AsType[*ValidationError](err); ok {
		*v = append(*v, invalid.Issues...)
	} else if err != nil {
		v.Require(false, "settings", "Some settings are incompatible.", "Reload settings and review the deployment configuration.")
	}
}

func (v Validation) Err(cause error) error {
	if len(v) == 0 {
		return nil
	}
	issues := slices.Clone(v)
	slices.SortFunc(issues, func(a, b ValidationIssue) int { return strings.Compare(a.Field, b.Field) })
	return &ValidationError{Issues: issues, Cause: cause}
}

func Invalid(field, message, hint string, cause error) error {
	return &ValidationError{Issues: []ValidationIssue{{Field: field, Message: message, Hint: hint}}, Cause: cause}
}
