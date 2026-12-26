package config

import (
	"maps"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

// Values projects only editable, public options. Durations use milliseconds.
func (s EditableSettings) Values() map[string]any {
	values := settings.PolicyValues(s.RoomDefaults)
	values["context_tracking_enabled"] = s.ContextTrackingEnabled
	values["code_execution.preload_mode"] = s.CodeExecution.PreloadMode
	values["code_execution.preload_timeout"] = s.CodeExecution.PreloadTimeout.Milliseconds()
	values["code_execution.preload_retries"] = s.CodeExecution.PreloadRetries
	values["creation.public_creation_enabled"] = s.Creation.PublicCreationEnabled
	values["reviewer.secret_length"] = s.Reviewer.SecretLength
	maps.Copy(values, s.Protection.Values())
	return values
}
