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
		if path == "/api/v1/capabilities" {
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
