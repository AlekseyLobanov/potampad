package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func TestRouteParity(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	loadJSON(t, "../../api/openapi.json", &spec)
	var want []string
	methods := []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}
	for path, operations := range spec.Paths {
		for method := range operations {
			if slices.Contains(methods, method) {
				want = append(want, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(want)

	router := NewRouter(config.Config{}, ping{})
	param := regexp.MustCompile(`:([a-z_]+)`)
	var got []string
	for _, route := range router.Routes() {
		if strings.HasPrefix(route.Path, "/api/v1/") {
			got = append(got, route.Method+" "+param.ReplaceAllString(route.Path, "{$1}"))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("Gin routes = %v, OpenAPI routes = %v", got, want)
	}
	for _, route := range got {
		method, path, _ := strings.Cut(route, " ")
		if path == "/api/v1/capabilities" || path == "/api/v1/version" {
			continue
		}
		path = regexp.MustCompile(`\{[a-z_]+\}`).ReplaceAllString(path, "demo")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusNotImplemented {
			t.Errorf("%s %s returned %d, want 501", method, path, response.Code)
		}
	}
}

func TestContractExamples(t *testing.T) {
	var examples struct {
		ContractVersion int            `json:"contract_version"`
		Capabilities    map[string]any `json:"capabilities"`
		Error           map[string]any `json:"not_implemented"`
		WS              map[string]any `json:"ws_update"`
		SSE             struct {
			ID    string         `json:"id"`
			Event string         `json:"event"`
			Data  map[string]any `json:"data"`
		} `json:"sse_update"`
	}
	loadJSON(t, "../../api/examples/v1.json", &examples)
	if examples.ContractVersion != 1 {
		t.Fatal("wrong examples version")
	}
	cfg := config.Config{
		RoomDefaults: settings.DefaultPolicy(),
		Alias:        config.Alias{AllowCustom: true, WordlistID: "en-common-v1", WordCount: 3, MinLength: 3, MaxLength: 64},
		Creation:     config.Creation{PublicCreationEnabled: true},
	}
	router := NewRouter(cfg, ping{})
	capabilities := httptest.NewRecorder()
	router.ServeHTTP(capabilities, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
	assertExample(t, capabilities, examples.Capabilities)

	failure := httptest.NewRecorder()
	router.ServeHTTP(failure, httptest.NewRequest(http.MethodPost, "/api/v1/rooms", nil))
	if id := failure.Header().Get("X-Request-ID"); id != "" {
		examples.Error["request_id"] = id
	}
	assertExample(t, failure, examples.Error)

	seq, ok := examples.WS["event_seq"].(float64)
	if !ok || strconv.FormatInt(int64(seq), 10) != examples.SSE.ID ||
		examples.SSE.Event != examples.WS["type"] || !reflect.DeepEqual(examples.SSE.Data, examples.WS) {
		t.Fatal("WS and SSE examples disagree")
	}
}

func assertExample(t *testing.T, response *httptest.ResponseRecorder, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func loadJSON(t *testing.T, path string, dst any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}

// Validate actual component and inline Schema Objects using the document's declared dialect.
// This guards client generation from newer JSON Schema syntax in an OpenAPI 3.0 contract.
func TestOpenAPISchemaDialect(t *testing.T) {
	var document map[string]any
	loadJSON(t, "../../api/openapi.json", &document)
	version, _ := document["openapi"].(string)
	if !strings.HasPrefix(version, "3.0.") {
		t.Fatalf("dialect checker requires OpenAPI3.0, got %q", version)
	}
	components, _ := document["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	for name, value := range schemas {
		checkOpenAPI30Schema(t, "components/schemas/"+name, value)
	}
	visitInlineSchemas(t, "document", document)
}

func visitInlineSchemas(t *testing.T, path string, value any) {
	t.Helper()
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if key == "schema" {
				checkOpenAPI30Schema(t, path+"/"+key, child)
			}
			visitInlineSchemas(t, path+"/"+key, child)
		}
	case []any:
		for i, child := range node {
			visitInlineSchemas(t, path+"/"+strconv.Itoa(i), child)
		}
	}
}

func checkOpenAPI30Schema(t *testing.T, path string, value any) {
	t.Helper()
	schema, ok := value.(map[string]any)
	if !ok {
		t.Errorf("%s: Schema Object must be an object", path)
		return
	}
	if kind, present := schema["type"]; present {
		name, isString := kind.(string)
		if !isString || !slices.Contains([]string{"object", "array", "string", "integer", "number", "boolean"}, name) {
			t.Errorf("%s: OpenAPI3.0 type must be a supported single string, got %v", path, kind)
		}
	}
	if _, present := schema["const"]; present {
		t.Errorf("%s: const is unsupported in OpenAPI3.0; use enum", path)
	}
	if nullable, present := schema["nullable"]; present {
		if _, ok := nullable.(bool); !ok {
			t.Errorf("%s: nullable must be boolean", path)
		}
	}
	checkNestedOpenAPI30Schemas(t, path, schema)
}

func checkNestedOpenAPI30Schemas(t *testing.T, path string, schema map[string]any) {
	t.Helper()
	properties, _ := schema["properties"].(map[string]any)
	for name, value := range properties {
		checkOpenAPI30Schema(t, path+"/properties/"+name, value)
	}
	for _, key := range []string{"items", "not", "additionalProperties"} {
		child, present := schema[key]
		if !present {
			continue
		}
		if _, isBoolean := child.(bool); isBoolean && key == "additionalProperties" {
			continue
		}
		checkOpenAPI30Schema(t, path+"/"+key, child)
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		children, _ := schema[key].([]any)
		for i, child := range children {
			checkOpenAPI30Schema(t, path+"/"+key+"/"+strconv.Itoa(i), child)
		}
	}
}

func TestFlexibleTimeWindowExamples(t *testing.T) {
	var examples struct {
		Room   storage.ManagedRoomInput `json:"room_create_end_only"`
		Action storage.GroupAction      `json:"window_update"`
	}
	loadJSON(t, "../../api/examples/classroom.json", &examples)
	if examples.Room.BeginAt != nil || examples.Room.EndAt == nil || !examples.Action.BeginAt.Set || examples.Action.BeginAt.Value != nil || examples.Action.EndAt.Set {
		t.Fatal("invalid flexible window examples")
	}
}

func TestClassroomExamples(t *testing.T) {
	var examples struct {
		Group      storage.GroupInput       `json:"group_create"`
		Room       storage.ManagedRoomInput `json:"room_create"`
		Metadata   storage.RoomMetadata     `json:"metadata"`
		Patch      storage.MetadataPatch    `json:"metadata_patch"`
		GroupPatch storage.GroupPatch       `json:"group_patch"`
		Summary    storage.GroupSummary     `json:"group_summary"`
		Key        string                   `json:"idempotency_key"`
	}
	loadJSON(t, "../../api/examples/classroom.json", &examples)
	if examples.Group.Title == "" || examples.Room.GroupID == nil || examples.Room.Content != "print('😀')\n" || examples.Room.BeginAt == nil || examples.Room.EndAt == nil || !examples.Room.BeginAt.Before(*examples.Room.EndAt) {
		t.Fatal("invalid classroom creation examples")
	}
	if examples.Metadata.Version != 1 || examples.Patch.ExpectedVersion != 1 || examples.Patch.Notes == nil || !examples.GroupPatch.ExpiresAt.Set || examples.GroupPatch.ExpiresAt.Value != nil || examples.Summary.Total != 1 || !validBrowserID(examples.Key) {
		t.Fatal("invalid classroom metadata examples")
	}
	var schema struct {
		Components struct{ Schemas map[string]json.RawMessage }
	}
	loadJSON(t, "../../api/openapi.json", &schema)
	for _, name := range []string{"ClassroomMetadata", "ClassroomMetadataPatch", "ClassroomGroup", "ClassroomGroupCreate", "ClassroomGroupPatch", "ClassroomGroupPage", "ClassroomGroupSummary", "ManagedRoom", "ManagedRoomCreate", "ManagedRoomPage", "ManagedRoomSummary"} {
		if len(schema.Components.Schemas[name]) == 0 {
			t.Errorf("missing classroom schema %s", name)
		}
	}
}
