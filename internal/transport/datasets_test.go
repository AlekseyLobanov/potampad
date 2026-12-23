package transport

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"go.uber.org/zap"

	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func TestClassroomFilesHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomFilesHTTP(t, driver) })
	}
}

func checkClassroomFilesHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	invoke := func(method, path, body, media, version, encoding string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(admin)
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("X-PotamPad-CSRF", "1")
		req.Header.Set("Content-Type", media)
		req.Header.Set("If-Match", version)
		req.Header.Set("Content-Encoding", encoding)
		if method == http.MethodPost {
			req.Header.Set("Idempotency-Key", fmt.Sprintf("019b3f00-0000-7000-8000-%012d", len(body)))
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: %d %s, want%d", method, path, response.Code, response.Body, want)
		}
		return response
	}
	created := invoke("POST", managementRoomsPath, `{"title":"Files","max_users":2}`, "application/json", "", "", 201)
	var room storage.ManagedRoom
	if err := json.Unmarshal(created.Body.Bytes(), &room); err != nil {
		t.Fatal(err)
	}
	invoke("GET", managementRoomsPath+"/bad-id/files", "", "", "", "", 404)
	invoke("GET", managementGroupsPath+"/bad-id/files", "", "", "", "", 404)
	invoke("GET", managementRoomsPath+"/"+strings.ToUpper(room.ID)+"/files", "", "", "", "", 200)
	base := managementRoomsPath + "/" + room.ID + "/files"
	file := base + "/data.csv"
	for _, name := range []string{"../bad", "bad%2Fname", "%252e%252e", "bad%5Cname"} {
		invoke("PUT", base+"/"+name, "x", "application/octet-stream", "", "", 400)
	}
	invoke("PUT", file, "x", "text/plain", "", "", 415)
	invoke("PUT", file, "x", "application/octet-stream", "", "gzip", 400)
	put := invoke("PUT", file, "original", "application/octet-stream", "", "", 201)
	version := put.Header().Get("ETag")
	invoke("PUT", file, "original", "application/octet-stream", `"stale"`, "", 412)
	invoke("PUT", file, "original", "application/octet-stream", "", "", 200)
	invoke("PUT", file, "changed", "application/octet-stream", "", "", 412)
	changed := invoke("PUT", file, "changed", "application/octet-stream", version, "", 200)
	got := invoke("GET", file, "", "", "", "", 200)
	if got.Body.String() != "changed" || got.Header().Get("Cache-Control") != "private, no-store" || got.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatal("file bytes/cache")
	}
	invoke("DELETE", file, "", "", "", "", 412)
	invoke("DELETE", file, "", "", changed.Header().Get("ETag"), "", 204)
	invoke("GET", file, "", "", "", "", 404)
	invoke("PUT", file, "original", "application/octet-stream", "", "", 201)
	participant := responseCookie(t, browserCall(router, "POST", "/api/v1/rooms/"+room.Alias+"/join", `{"display_name":"Student","protocol_version":3}`, nil))
	projection := browserCall(router, "GET", "/api/v1/rooms/"+room.Alias+"/files", "", participant)
	if projection.Code != 200 || strings.Contains(projection.Body.String(), `"scope"`) || strings.Contains(projection.Body.String(), room.ID) {
		t.Fatalf("private projection %d %s", projection.Code, projection.Body)
	}
	unauthorized := browserCall(router, "GET", "/api/v1/rooms/"+room.Alias+"/files/data.csv", "", nil)
	if unauthorized.Code != 401 {
		t.Fatal("anonymous read", unauthorized.Code)
	}
	invoke("PUT", base+"/frozen", "x", "application/octet-stream", "", "", 409)
	for _, body := range []string{`{"prelude":"` + strings.Repeat("x", (64<<10)+1) + `"}`, `{"postlude":"` + strings.Repeat("x", (64<<10)+1) + `"}`, "{\"prelude\":\"\xff\"}", `{"prelude":"\ud800"}`, `{"postlude":"\u0000"}`} {
		invoke("POST", managementRoomsPath, body, "application/json", "", "", 400)
	}
	invoke("POST", managementRoomsPath, `{"prelude":"`+strings.Repeat("x", 64<<10)+`"}`, "application/json", "", "", 409)
}

func TestRuntimeErrorEnvelope(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, "POST", "/api/v1/rooms", `{"alias":"runtime-error","display_name":"Owner"}`, nil))
	base := "/api/v1/rooms/runtime-error"
	client := browserCall(router, "POST", base+"/clients", `{"protocol_version":2}`, owner)
	var bootstrap struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(client.Body.Bytes(), &bootstrap); err != nil {
		t.Fatal(err)
	}
	enable := `{"request_id":"019b3f00-0000-7000-8000-000000000033","client_id":"` + bootstrap.ClientID + `","enabled":true}`
	response := browserCall(router, "PUT", base+"/execution/settings", enable, owner)
	if response.Code != 200 {
		t.Fatalf("enable %d %s", response.Code, response.Body)
	}
	preparation := browserCall(router, "GET", base+"/execution/preparation", "", owner)
	if preparation.Code != 409 || !strings.Contains(preparation.Body.String(), `"code":"runtime_unavailable"`) {
		t.Fatalf("runtime unavailable mapping %d %s", preparation.Code, preparation.Body)
	}
}

func transportRuntime(t *testing.T, worker string) (fstest.MapFS, string, []byte) {
	t.Helper()
	files := fstest.MapFS{}
	assets := map[string]webui.RuntimeAsset{}
	for _, key := range []string{"library", "loader", "lock", "module", "wasm", "worker"} {
		data := []byte(key)
		if key == "worker" {
			data = []byte(worker)
		}
		hash := sha256.Sum256(data)
		digest := hex.EncodeToString(hash[:])
		name := key + "-" + digest[:16] + ".js"
		files["runtime/"+name] = &fstest.MapFile{Data: data}
		assets[key] = webui.RuntimeAsset{File: name, SHA256: digest, Bytes: int64(len(data))}
	}
	encoded, _ := json.Marshal(assets)
	body := `{"profile_id":"python-base","python_version":"3.14.2","pyodide_version":"314.0.8","assets":` + string(encoded) + `,"packages":[]}`
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	raw := []byte(body[:len(body)-1] + `,"digest":"` + digest + `"}` + "\n")
	files["runtime/python-base.json"] = &fstest.MapFile{Data: raw}
	files["runtime/manifests/"+digest+".json"] = &fstest.MapFile{Data: raw}
	return files, digest, raw
}

func TestClassroomPreparationHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkPreparationHTTP(t, driver) })
	}
}

func checkPreparationHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	files, digest, _ := transportRuntime(t, "worker")
	store := storage.NewRooms(driver, zap.NewNop(), db, webui.NewRuntimeRegistry(files))
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), store)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	router := NewAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(driver, db, zap.NewNop()), zap.NewNop())
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	execution.PreloadMode = "before_join"
	policy.CodeExecution = &execution
	managed, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000022", storage.ManagedRoomInput{MaxUsers: new(1), Notes: "secret notes", Content: "secret document", Prelude: "private_prepare()", Postlude: "private_check()", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutFile(t.Context(), storage.FileOwner{Scope: "room", ID: managed.ID, Principal: storage.Principal{Kind: storage.PrincipalAdmin}}, "secret-data.csv", strings.NewReader("private bytes"), ""); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/rooms/" + managed.Alias
	availability := browserCall(router, "GET", base+"/availability", "", nil)
	if availability.Code != 200 || !strings.Contains(availability.Body.String(), digest) {
		t.Fatalf("availability %d %s", availability.Code, availability.Body)
	}
	if unauthorized := browserCall(router, "GET", base+"/execution/preparation", "", nil); unauthorized.Code != 401 {
		t.Fatal("anonymous preparation", unauthorized.Code)
	}
	participant := responseCookie(t, browserCall(router, "POST", base+"/join", `{"display_name":"Student","protocol_version":3}`, nil))
	bootstrap := browserCall(router, "POST", base+"/clients", `{"protocol_version":3}`, participant)
	if bootstrap.Code != 201 {
		t.Fatalf("bootstrap %d %s", bootstrap.Code, bootstrap.Body)
	}
	for _, data := range []string{availability.Body.String(), bootstrap.Body.String()} {
		for _, private := range []string{"secret notes", "secret document", "private_prepare", "private_check", "secret-data.csv", "private bytes"} {
			if strings.Contains(data, private) && (data != bootstrap.Body.String() || private != "secret document") {
				t.Fatal("private runtime metadata leak", private)
			}
		}
	}
	preparation := browserCall(router, "GET", base+"/execution/preparation", "", participant)
	var value map[string]any
	if err := json.Unmarshal(preparation.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if preparation.Code != 200 || len(value) != 3 || value["prelude"] != "private_prepare()" || value["postlude"] != "private_check()" || preparation.Header().Get("Cache-Control") != noStore {
		t.Fatalf("preparation %d %s", preparation.Code, preparation.Body)
	}
	checkPreparationReviewers(t, router, store, managed, base)
}

func checkPreparationReviewers(t *testing.T, router http.Handler, store *storage.Rooms, managed storage.ManagedRoom, base string) {
	t.Helper()
	secret, _, err := store.ManagementReviewerLink(t.Context(), managed.ID, storage.Principal{Kind: storage.PrincipalAdmin}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reviewer := responseCookie(t, browserCall(router, "POST", base+"/reviewer", `{"display_name":"Teacher","secret":"`+secret+`","protocol_version":3}`, nil))
	if got := browserCall(router, "GET", base+"/execution/preparation", "", reviewer); got.Code != 200 {
		t.Fatalf("full reviewer preparation %d %s", got.Code, got.Body)
	}
	// A delegated session has review access without execution permission.
	raw := access.SessionToken()
	digest := access.Hash(raw)
	if _, err := store.DelegateReview(t.Context(), managed.ID, digest, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, base+"/execution/preparation", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != 403 || !strings.Contains(response.Body.String(), `"code":"forbidden"`) {
		t.Fatalf("delegate preparation %d %s", response.Code, response.Body)
	}
	if _, _, err := store.CloseManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, managed.ID); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"/files", "/files/secret-data.csv"} {
		if got := browserCall(router, "GET", base+suffix, "", reviewer); got.Code != 200 {
			t.Fatalf("review after close %d %s", got.Code, got.Body)
		}
	}
	if got := browserCall(router, "GET", base+"/execution/preparation", "", reviewer); got.Code != 410 {
		t.Fatalf("closed reviewer preparation %d %s", got.Code, got.Body)
	}
}

func TestClassroomFilesOutputNegotiation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkFileNegotiation(t, driver) })
	}
}

func checkFileNegotiation(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	managed, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000044", storage.ManagedRoomInput{Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	original := strings.Repeat("sample,data\n", 1024)
	info, err := store.PutFile(t.Context(), storage.FileOwner{Scope: "room", ID: managed.ID, Principal: storage.Principal{Kind: storage.PrincipalAdmin}}, "data.csv", strings.NewReader(original), "")
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	participant := responseCookie(t, browserCall(router, "POST", "/api/v1/rooms/"+managed.Alias+"/join", `{"display_name":"Student"}`, nil))
	for _, encoding := range []string{"gzip", "gzip;q=0", "br, gzip;q=1.0"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/rooms/"+managed.Alias+"/files/data.csv", nil)
		request.AddCookie(participant)
		request.Header.Set("Accept-Encoding", encoding)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("ETag") != strconv.Quote(info.Version) || response.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("file response %d %v", response.Code, response.Header())
		}
		body := response.Body.Bytes()
		if encoding == "gzip;q=0" {
			if response.Header().Get("Content-Encoding") != "" {
				t.Fatal("q=0 compressed")
			}
		} else {
			if response.Header().Get("Content-Encoding") != "gzip" {
				t.Fatal("positive gzip negotiation ignored")
			}
			reader, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			body, err = io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		hash := sha256.Sum256(body)
		if string(body) != original || int64(len(body)) != info.SizeBytes || hex.EncodeToString(hash[:]) != info.SHA256 {
			t.Fatal("negotiation changed raw identity")
		}
		if length := response.Header().Get("Content-Length"); length != "" && length != strconv.Itoa(response.Body.Len()) {
			t.Fatal("wrong encoded content length")
		}
	}
}

func TestClassroomRuntimeProtocolOneShape(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg, db := managementDatabase(t, driver)
			router := roomRouterForDatabase(t, cfg, db, false)
			created := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"runtime-v1-shape","display_name":"Reviewer"}`, nil)
			if created.Code != http.StatusCreated {
				t.Fatalf("create %d %s", created.Code, created.Body)
			}
			bootstrap := browserCall(router, http.MethodPost, "/api/v1/rooms/runtime-v1-shape/clients", `{"protocol_version":1}`, responseCookie(t, created))
			if bootstrap.Code != http.StatusCreated {
				t.Fatalf("v1 bootstrap %d %s", bootstrap.Code, bootstrap.Body)
			}
			var value struct {
				Execution map[string]any `json:"execution"`
			}
			if err := json.Unmarshal(bootstrap.Body.Bytes(), &value); err != nil {
				t.Fatal(err)
			}
			if len(value.Execution) != 3 || value.Execution["enabled"] != false || value.Execution["show_active"] != false || value.Execution["active_run"] != nil {
				t.Fatalf("protocol1 execution shape changed %s", bootstrap.Body)
			}
			if _, ok := value.Execution["runtime"]; ok {
				t.Fatal("protocol1 gained runtime")
			}
		})
	}
}
