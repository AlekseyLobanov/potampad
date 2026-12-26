package transport

import (
	"encoding/json"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

func TestProtectionSettingsContractMatchesRuntime(t *testing.T) {
	type objectSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var document struct {
		Components struct {
			Schemas map[string]objectSchema `json:"schemas"`
		} `json:"components"`
	}
	loadJSON(t, "../../api/openapi.json", &document)
	overrides := document.Components.Schemas["Overrides"].Properties
	var values objectSchema
	if err := json.Unmarshal(document.Components.Schemas["AdminSettings"].Properties["values"], &values); err != nil {
		t.Fatal(err)
	}
	for key, value := range config.DefaultProtection().Values() {
		want := "integer"
		switch value.(type) {
		case bool:
			want = "boolean"
		case float64:
			want = "number"
		}
		for name, properties := range map[string]map[string]json.RawMessage{"Overrides": overrides, "values": values.Properties} {
			field, ok := properties[key]
			if !ok {
				t.Errorf("%s is missing %s", name, key)
				continue
			}
			var schema struct {
				Type     string `json:"type"`
				Nullable bool   `json:"nullable"`
			}
			if err := json.Unmarshal(field, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.Type != want || schema.Nullable != (name == "Overrides") {
				t.Errorf("%s %s schema does not match runtime/reset semantics", name, key)
			}
		}
	}
	for _, properties := range []map[string]json.RawMessage{overrides, values.Properties} {
		if _, exposed := properties["protection.pow.secret"]; exposed {
			t.Fatal("signing secret exposed in editable contract")
		}
	}
}
