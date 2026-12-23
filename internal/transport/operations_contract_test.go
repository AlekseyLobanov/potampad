package transport

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClassroomOperationsOpenAPI(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Description string `json:"description"`
			} `json:"schemas"`
		} `json:"components"`
		Paths map[string]json.RawMessage `json:"paths"`
	}
	loadJSON(t, "../../api/openapi.json", &doc)
	description := doc.Components.Schemas["ManagedRoomPatch"].Description
	if !strings.Contains(description, "temporal") || strings.Contains(description, "At least title or notes") {
		t.Errorf("temporal-only PATCH contradicted by schema: %s", description)
	}
	var path map[string]struct {
		Responses map[string]json.RawMessage `json:"responses"`
	}
	if err := json.Unmarshal(doc.Paths["/api/v1/manage/rooms/{id}"], &path); err != nil {
		t.Fatal(err)
	}
	replies := path["patch"].Responses
	if _, ok := replies["410"]; !ok {
		t.Error("temporal closed/expired response410 absent")
	}
	for _, code := range []string{"deadline_in_past", "invalid_request"} {
		if !strings.Contains(string(replies["409"]), code) {
			t.Errorf("409 outcome %s absent", code)
		}
	}
	if !strings.Contains(string(replies["200"]), "ClassroomMetadata") {
		t.Fatal("PATCH lost compatible metadata200 projection")
	}
}
