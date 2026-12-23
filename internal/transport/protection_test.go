package transport

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	altcha "github.com/altcha-org/altcha-lib-go/v2"
	"go.uber.org/zap"
)

func TestPublicCreateRequiresProofAndEarlyRateRejects(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Protection.PoW.CreateEnabled = true
	cfg.Protection.PoW.Secret = "test-secret"
	cfg.Protection.PoW.CreateCost = 1
	cfg.Protection.CoarseMultiplier = 1
	cfg.Protection.Limits.Create = config.Rate{PerMinute: 0.01, Burst: 1}
	router := runtimeProtectionRouter(t, cfg, db)
	rejected := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"display_name":"Creator"}`, nil)
	if rejected.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing proof: %d %s", rejected.Code, rejected.Body)
	}
	challenge := browserCall(router, http.MethodPost, "/api/v1/protection/challenge", `{"action":"create"}`, nil)
	if challenge.Code != http.StatusOK {
		t.Fatalf("challenge: %d %s", challenge.Code, challenge.Body)
	}
	var response struct {
		Required  bool
		Challenge json.RawMessage
	}
	if err := json.Unmarshal(challenge.Body.Bytes(), &response); err != nil || !response.Required || len(response.Challenge) == 0 {
		t.Fatal("missing challenge", err)
	}
	// The coarse gate rejects before the malformed JSON is decoded.
	got := httptest.NewRecorder()
	router.ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/api/v1/rooms", strings.NewReader("broken")))
	if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
		t.Fatalf("late rate rejection: %d", got.Code)
	}
}

func proofCall(router http.Handler, method, path, body, proof, authorization string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set(csrfHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if proof != "" {
		req.Header.Set(proofHeader, proof)
	}
	if authorization != "" {
		req.Header.Set("Authorization", "Bearer "+authorization)
	}
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, req)
	return reply
}

func runtimeProtectionRouter(t *testing.T, cfg config.Config, db *sql.DB) http.Handler {
	t.Helper()
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	runtime := runtimeconfig.New(cfg, zap.NewNop(), repo)
	if err := runtime.Refresh(t.Context(), "startup"); err != nil {
		t.Fatal(err)
	}
	service, err := room.NewService(room.Config{Runtime: runtime, Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Runtime: runtime, Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, repo)
	return NewAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(cfg.Database.Driver, db, zap.NewNop()), zap.NewNop())
}

func solveHTTPProof(t *testing.T, router http.Handler, action, alias string, cookie *http.Cookie) string {
	t.Helper()
	path := challengePath
	if action == exportAction {
		path = "/api/v1/rooms/" + alias + "/protection/challenge"
	}
	reply := browserCall(router, http.MethodPost, path, `{"action":"`+action+`"}`, cookie)
	if reply.Code != http.StatusOK {
		t.Fatalf("challenge: %d %s", reply.Code, reply.Body)
	}
	var payload struct {
		Required  bool
		Challenge altcha.Challenge
	}
	if err := json.Unmarshal(reply.Body.Bytes(), &payload); err != nil || !payload.Required {
		t.Fatalf("challenge: %v", err)
	}
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: payload.Challenge, DeriveKey: altcha.DeriveKeyPBKDF2(), Timeout: time.Second})
	if err != nil || solution == nil {
		t.Fatalf("solve: %v", err)
	}
	raw, err := json.Marshal(altcha.Payload{Challenge: payload.Challenge, Solution: *solution})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestCreateAndExportProofAuthorization(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Protection.PoW.Secret = "test-secret"
	cfg.Protection.PoW.CreateEnabled = true
	cfg.Protection.PoW.ExportEnabled = true
	cfg.Protection.PoW.CreateCost = 1
	cfg.Protection.PoW.ExportCost = 1
	router := roomRouterForDatabase(t, cfg, db, true)
	proof := solveHTTPProof(t, router, createAction, "", nil)
	created := proofCall(router, "POST", roomsPath, `{"alias":"proof-room","display_name":"Owner"}`, proof, "", nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	owner := responseCookie(t, created)
	repeated := proofCall(router, "POST", roomsPath, `{"alias":"proof-repeat","display_name":"Owner"}`, proof, "", nil)
	if repeated.Code != http.StatusBadRequest {
		t.Fatalf("proof reused: %d", repeated.Code)
	}
	base := "/api/v1/rooms/proof-room"
	if got := browserCall(router, "GET", base+"/history/export", "", owner); got.Code != http.StatusPreconditionRequired {
		t.Fatalf("cookie export exempt: %d", got.Code)
	}
	if got := proofCall(router, "GET", base+"/history/export", "", "", owner.Value, nil); got.Code != http.StatusPreconditionRequired {
		t.Fatalf("room Bearer exempt: %d", got.Code)
	}
	exportProof := solveHTTPProof(t, router, exportAction, "proof-room", owner)
	if got := proofCall(router, "GET", base+"/history/export", "", exportProof, "", owner); got.Code != http.StatusOK {
		t.Fatalf("export: %d %s", got.Code, got.Body)
	}
	guest := responseCookie(t, browserCall(router, "POST", base+"/join", `{"display_name":"Guest"}`, nil))
	if got := browserCall(router, "GET", base+"/history/export", "", guest); got.Code != http.StatusForbidden {
		t.Fatalf("guest rights changed: %d", got.Code)
	}
}

func TestGlobalAndDelegatedProofExemptions(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Creation.PublicCreationEnabled = false
	cfg.Protection.PoW.Secret = "test-secret"
	cfg.Protection.PoW.CreateEnabled = true
	cfg.Protection.PoW.ExportEnabled = true
	router := roomRouterForDatabase(t, cfg, db, true)
	administrator := responseCookie(t, browserCall(router, "POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	tokenReply := browserCall(router, "POST", apiTokensPath, `{"label":"Automation"}`, administrator)
	var token struct{ Secret string }
	if err := json.Unmarshal(tokenReply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	created := proofCall(router, "POST", managementRoomsPath, `{"alias":"global-proof","display_name":"Automation"}`, "", token.Secret, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("API create: %d %s", created.Code, created.Body)
	}
	var room struct {
		Room    struct{ ID string }
		Session struct{ Token string }
	}
	if err := json.Unmarshal(created.Body.Bytes(), &room); err != nil || room.Session.Token == "" {
		t.Fatal("normal Bearer room session missing", err)
	}
	if got := proofCall(router, "GET", "/api/v1/manage/rooms/"+room.Room.ID+"/history/export", "", "", token.Secret, nil); got.Code != http.StatusOK {
		t.Fatalf("API export: %d %s", got.Code, got.Body)
	}
	if got := proofCall(router, "GET", "/api/v1/manage/rooms/"+room.Room.ID+"/history/export", "", "", room.Session.Token, nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("room token authenticated globally: %d", got.Code)
	}
	delegated := responseCookie(t, browserCall(router, "POST", adminRoomsPath+"/"+room.Room.ID+"/review", "", administrator))
	if got := browserCall(router, "GET", "/api/v1/rooms/global-proof/history/export", "", delegated); got.Code != http.StatusOK {
		t.Fatalf("delegated export: %d %s", got.Code, got.Body)
	}
	if got := browserCall(router, "POST", adminRoomsPath, `{"alias":"admin-proof","display_name":"Admin"}`, administrator); got.Code != http.StatusCreated {
		t.Fatalf("admin create: %d %s", got.Code, got.Body)
	}
	metrics := browserCall(router, http.MethodGet, cfg.Metrics.Endpoint(), "", nil)
	if !strings.Contains(metrics.Body.String(), "potampad_export_duration_seconds_count 2\n") {
		t.Fatal("management export not included in duration metric")
	}
}

func TestExecutionAdmissionUsesVerifiedIdentity(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Protection.Limits.Execution = config.Rate{PerMinute: 0.01, Burst: 1}
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	runtime := runtimeconfig.New(cfg, zap.NewNop(), repo)
	if err := runtime.Refresh(t.Context(), "startup"); err != nil {
		t.Fatal(err)
	}
	service, err := room.NewService(room.Config{Runtime: runtime, Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(cfg, db, service)
	created := browserCall(router, "POST", roomsPath, `{"alias":"execution-identity","display_name":"Owner"}`, nil)
	owner := responseCookie(t, created)
	path := "/api/v1/rooms/execution-identity/execution/settings"
	for range 2 {
		if got := proofCall(router, "PUT", path, `{}`, "", "unverified", nil); got.Code != http.StatusUnauthorized {
			t.Fatalf("invalid credential consumed identity admission: %d", got.Code)
		}
	}
	if got := browserCall(router, "PUT", path, `{}`, owner); got.Code != http.StatusBadRequest {
		t.Fatalf("verified admission: %d", got.Code)
	}
	if got := proofCall(router, "PUT", path, `{}`, "", owner.Value, nil); got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
		t.Fatalf("cookie/Bearer identity budget differs: %d", got.Code)
	}
	terminal := "/api/v1/rooms/execution-identity/runs/unknown/stop"
	if got := browserCall(router, "POST", terminal, `{}`, owner); got.Code == http.StatusTooManyRequests {
		t.Fatal("terminal command shares start budget")
	}
}

func TestUnknownManagementRoutesUseEarlyAuthenticationBudget(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Protection.CoarseMultiplier = 1
	cfg.Protection.Limits.APIAuth = config.Rate{PerMinute: 0.01, Burst: 1}
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	_, token, err := repo.CreateAPIToken(t.Context(), "unknown routes", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	router := runtimeProtectionRouter(t, cfg, db)
	if got := proofCall(router, "GET", "/api/v1/manage/not-registered", "", "", token, nil); got.Code != http.StatusNotFound {
		t.Fatalf("initial route admission: %d", got.Code)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/manage/not-registered", "/api/v1/manage/settings"} {
		got := proofCall(router, "POST", path, `{}`, "", token, nil)
		if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
			t.Fatalf("unknown route reached DB after coarse budget: %d", got.Code)
		}
	}
}
