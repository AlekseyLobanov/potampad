package transport

import (
	"encoding/json"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A deliberately limited test-only evaluator for the keywords used in the
// generated history schema. Unknown keywords fail while loading the schema.
// This keeps contract instance tests independent of the export DTO and avoids
// introducing a production schema-validation dependency.
type historySchemaNode struct {
	Dialect              string                        `json:"$schema"`
	Title                string                        `json:"title"`
	Definitions          map[string]*historySchemaNode `json:"definitions"`
	Ref                  string                        `json:"$ref"`
	OneOf                []*historySchemaNode          `json:"oneOf"`
	Type                 any                           `json:"type"`
	Properties           map[string]*historySchemaNode `json:"properties"`
	Required             []string                      `json:"required"`
	AdditionalProperties *bool                         `json:"additionalProperties"`
	Items                *historySchemaNode            `json:"items"`
	Enum                 []any                         `json:"enum"`
	Format               string                        `json:"format"`
	Pattern              string                        `json:"pattern"`
	Description          string                        `json:"description"`
	Minimum              *float64                      `json:"minimum"`
	Maximum              *float64                      `json:"maximum"`
}

func historySchema(t *testing.T) *historySchemaNode {
	t.Helper()
	var raw json.RawMessage
	loadJSON(t, "../../api/history.schema.json", &raw)
	var schema historySchemaNode
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&schema); err != nil {
		t.Fatal(err)
	}
	return &schema
}

func schemaAccepts(root, node *historySchemaNode, value any) bool {
	if node == nil {
		return false
	}
	if node.Ref != "" {
		return schemaAccepts(root, root.Definitions[strings.TrimPrefix(node.Ref, "#/definitions/")], value)
	}
	if len(node.OneOf) > 0 {
		return schemaOneOf(root, node.OneOf, value)
	}
	if len(node.Enum) > 0 && !slices.ContainsFunc(node.Enum, func(member any) bool { return reflect.DeepEqual(member, value) }) {
		return false
	}
	if types, ok := node.Type.([]any); ok {
		return schemaTypeUnion(root, node, types, value)
	}
	switch node.Type {
	case "object":
		object, ok := value.(map[string]any)
		return ok && schemaObject(root, node, object)
	case "array":
		array, ok := value.([]any)
		return ok && schemaArray(root, node, array)
	case "string":
		str, ok := value.(string)
		return ok && schemaString(node, str)
	case "integer":
		num, ok := value.(float64)
		return ok && math.Trunc(num) == num && schemaNumber(node, num)
	case "boolean":
		_, ok := value.(bool)
		return ok
	default:
		return false
	}
}

func schemaOneOf(root *historySchemaNode, options []*historySchemaNode, value any) bool {
	matches := 0
	for _, choice := range options {
		if schemaAccepts(root, choice, value) {
			matches++
		}
	}
	return matches == 1
}

func schemaTypeUnion(root, node *historySchemaNode, types []any, value any) bool {
	if value == nil {
		return slices.Contains(types, any("null"))
	}
	for _, kind := range types {
		scalar := *node
		scalar.Type = kind
		if schemaAccepts(root, &scalar, value) {
			return true
		}
	}
	return false
}

func schemaObject(root, node *historySchemaNode, object map[string]any) bool {
	for _, key := range node.Required {
		if _, present := object[key]; !present {
			return false
		}
	}
	for key, value := range object {
		child, present := node.Properties[key]
		if present && !schemaAccepts(root, child, value) {
			return false
		}
		if !present && node.AdditionalProperties != nil && !*node.AdditionalProperties {
			return false
		}
	}
	return true
}

func schemaArray(root, node *historySchemaNode, array []any) bool {
	for _, value := range array {
		if !schemaAccepts(root, node.Items, value) {
			return false
		}
	}
	return true
}

func schemaNumber(node *historySchemaNode, value float64) bool {
	return (node.Minimum == nil || value >= *node.Minimum) && (node.Maximum == nil || value <= *node.Maximum)
}

func schemaString(node *historySchemaNode, value string) bool {
	if node.Pattern != "" && !regexp.MustCompile(node.Pattern).MatchString(value) {
		return false
	}
	switch node.Format {
	case "":
		return true
	case "date-time":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	case "uuid":
		return regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`).MatchString(value)
	default:
		return false
	}
}

func assertHistorySchema(t *testing.T, data []byte) {
	t.Helper()
	schema := historySchema(t)
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if !schemaAccepts(schema, schema, value) {
		t.Fatalf("history does not match public schema: %.3000s", data)
	}
}

func TestHistorySchemaExamples(t *testing.T) {
	schema := historySchema(t)
	for _, file := range []string{"history.json", "history-v1.json"} {
		var example map[string]any
		loadJSON(t, "../../api/examples/"+file, &example)
		if !schemaAccepts(schema, schema, example) {
			t.Fatalf("invalid example %s", file)
		}
	}
	for _, tc := range []struct {
		key    string
		value  any
		remove bool
	}{
		{key: "unexpected", value: true},
		{key: "groups", remove: true},
		{key: "pending_group", value: false},
		{key: "format_version", value: 3.0},
		{key: "summary", remove: true},
		{key: "events", value: map[string]any{}},
	} {
		var example map[string]any
		loadJSON(t, "../../api/examples/history.json", &example)
		if tc.remove {
			delete(example, tc.key)
		} else {
			example[tc.key] = tc.value
		}
		if schemaAccepts(schema, schema, example) {
			t.Errorf("accepted incorrect %s", tc.key)
		}
	}
}

func TestHistorySchemaRealReviewerResponse(t *testing.T) {
	router, _ := roomTestRouter(t)
	created := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil)
	owner := responseCookie(t, created)
	assertExport := func(final bool) {
		response := browserCall(router, http.MethodGet, editRoom+"/history/export", "", owner)
		if response.Code != http.StatusOK {
			t.Fatalf("export %d: %s", response.Code, response.Body.String())
		}
		assertHistorySchema(t, response.Body.Bytes())
		if response.Header().Get("X-PotamPad-History-Version") != "2" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("export headers: %v", response.Header())
		}
		name := response.Header().Get("Content-Disposition")
		if strings.Contains(name, "-live-history.json") == final {
			t.Fatalf("incorrect live marker: %s", name)
		}
	}
	assertExport(false)
	client := editorClient(t, router, owner)
	push := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + client + `","updates":[{"changes":[[0,"😀"]],"input_kind":"paste"},{"changes":[2,[0,"β"]],"input_kind":"typing"}]}`
	if response := browserCall(router, http.MethodPost, editRoom+"/updates", push, owner); response.Code != 200 {
		t.Fatalf("push %d: %s", response.Code, response.Body.String())
	}
	assertExport(false)
	createdNote := browserCall(router, http.MethodPost, editRoom+"/history/notes", `{"text":"original","revision":1}`, owner)
	var note struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdNote.Body.Bytes(), &note); err != nil || createdNote.Code != http.StatusCreated || note.ID == "" {
		t.Fatalf("note %d: %s (%v)", createdNote.Code, createdNote.Body.String(), err)
	}
	if response := browserCall(router, http.MethodPost, editRoom+"/close", "", owner); response.Code != http.StatusOK {
		t.Fatalf("close %d: %s", response.Code, response.Body.String())
	}
	updatedNote := browserCall(router, http.MethodPatch, editRoom+"/history/notes/"+note.ID, `{"text":"updated","expected_version":1}`, owner)
	if updatedNote.Code != http.StatusOK {
		t.Fatalf("update note %d: %s", updatedNote.Code, updatedNote.Body.String())
	}
	assertExport(true)
}

func TestLegacyHistorySchemaContextWithoutClientID(t *testing.T) {
	schema := historySchema(t)
	for _, tc := range []struct {
		file  string
		valid bool
	}{
		{"history-v1.json", true},
		{"history.json", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			var example map[string]any
			loadJSON(t, "../../api/examples/"+tc.file, &example)
			var review map[string]any
			if tc.valid {
				review = map[string]any{"through_event_seq": 3.0, "through_review_seq": 1.0, "notes": []any{}, "note_changes": []any{}}
				example["review"] = review
			} else {
				review = example["review"].(map[string]any)
				review["through_review_seq"] = 1.0
			}
			review["intervals"] = []any{map[string]any{
				"id": "legacy-interval", "participant_id": "019b3f00-0000-7000-8000-000000000003", "display_name": "Alex",
				"kind": "window_unfocused", "source": "browser", "observed_at": "2026-12-20T10:00:10Z",
				"started_at": nil, "ended_at": nil, "finished": true, "review_seq": 1.0,
			}}
			if schemaAccepts(schema, schema, example) != tc.valid {
				t.Fatalf("incorrect acceptance of client_id omission from %s", tc.file)
			}
			// Newer v1 exports and v2 exports both carry the client identity.
			review["intervals"].([]any)[0].(map[string]any)["client_id"] = "019b3f00-0000-7000-8000-000000000004"
			if !schemaAccepts(schema, schema, example) {
				t.Fatalf("rejected client_id in %s", tc.file)
			}
		})
	}
}
