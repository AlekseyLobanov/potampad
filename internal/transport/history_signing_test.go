package transport

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestSignedClassroomExports(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkSignedClassroomExports(t, driver) })
	}
}

func signingEnvironment(t *testing.T) ed25519.PublicKey {
	t.Helper()
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "history-signing.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POTAMPAD_HISTORY_SIGNING_ENABLED", "true")
	t.Setenv("POTAMPAD_HISTORY_SIGNING_PRIVATE_KEY_FILE", path)
	return private.Public().(ed25519.PublicKey)
}

func checkSignedClassroomExports(t *testing.T, driver string) {
	t.Helper()
	public := signingEnvironment(t)
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), store)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	})
	exports := storage.NewClassroomExports(store, stage, cfg.HistorySigner())
	router := NewAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(driver, db, zap.NewNop()), zap.NewNop(), exports)
	principal := storage.Principal{Kind: storage.PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), principal, "11111111-1111-4111-8111-111111111111", storage.GroupInput{Title: "signed group"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.CreateManagedRoom(t.Context(), principal, "22222222-2222-4222-8222-222222222222", storage.ManagedRoomInput{GroupID: &group.ID, Content: "print('😀')\n", Language: "python", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateManagedRoom(t.Context(), principal, "33333333-3333-4333-8333-333333333333", storage.ManagedRoomInput{GroupID: &group.ID, Content: "print('second')\n", Language: "python", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CloseManagedRoom(t.Context(), principal, second.ID); err != nil {
		t.Fatal(err)
	}
	editSignedClassroom(t, store, first.Alias)
	checkSignedHTTPPaths(t, router, cfg.Admin.Token, group.ID, first, public)
}

func editSignedClassroom(t *testing.T, store *storage.Rooms, alias string) {
	t.Helper()
	token := access.Hash("signed classroom student")
	if _, err := store.Join(t.Context(), storage.JoinInput{Alias: alias, DisplayName: "Student", Token: token, ProtocolVersion: 3}); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.BootstrapVersion(t.Context(), alias, token, 3)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: alias, Token: token}
	request := collaboration.BatchRequest{ProtocolVersion: 3, ClientID: client, BatchID: "019b3f00-0000-7000-8000-000000000022", Updates: []collaboration.Edit{
		{Changes: json.RawMessage(`[[0,"# edit",""],12]`), InputKind: "typing"},
		{Changes: json.RawMessage(`[[0,"# 😀",""],19]`), InputKind: "paste"},
	}}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, request); err != nil {
		t.Fatal(err)
	}
}

func checkSignedHTTPPaths(t *testing.T, router http.Handler, adminToken, groupID string, first storage.ManagedRoom, public ed25519.PublicKey) {
	t.Helper()
	call := managementCallerFor(t, router)
	cookie := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+adminToken+`"}`, "", nil, true, 200))
	tokenReply := call("POST", apiTokensPath, `{"label":"signed export"}`, "", cookie, true, 201)
	var token struct{ Secret string }
	if err := json.Unmarshal(tokenReply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	reviewer := prepareSignedNotes(t, call, token.Secret, first)
	groupPath := "/api/v1/manage/groups/" + groupID + "/artifacts.zip"
	roomPath := "/api/v1/manage/rooms/" + first.ID
	call("GET", groupPath, "", "", nil, false, 401)
	archive := call("GET", groupPath, "", token.Secret, nil, false, 200)
	checkSignedGroup(t, archive.Body.Bytes(), public)
	for _, path := range []string{roomPath + "/artifacts/history", roomPath + "/history/export"} {
		call("GET", path, "", "", nil, false, 401)
		got := call("GET", path, "", token.Secret, nil, false, 200)
		checkSignedHistory(t, got.Body.Bytes(), public)
		name := got.Header().Get("Content-Disposition")
		if !strings.HasPrefix(name, `attachment; filename="`+first.Alias+"-") || !strings.HasSuffix(name, `-r2-live-history.json"`) {
			t.Fatal("inconsistent history download filename", name)
		}
	}
	got := call("GET", "/api/v1/rooms/"+first.Alias+"/history/export", "", "", reviewer, true, 200)
	checkSignedHistory(t, got.Body.Bytes(), public)
}

func prepareSignedNotes(t *testing.T, call managementCaller, token string, first storage.ManagedRoom) *http.Cookie {
	t.Helper()
	grant := call("POST", "/api/v1/manage/rooms/"+first.ID+"/reviewer-links", "", token, nil, false, 201)
	var link struct {
		Secret string `json:"reviewer_secret"`
	}
	if err := json.Unmarshal(grant.Body.Bytes(), &link); err != nil || link.Secret == "" {
		t.Fatal("missing signed-history reviewer grant", err)
	}
	base := "/api/v1/rooms/" + first.Alias
	reviewer := responseCookie(t, call("POST", base+"/reviewer", `{"secret":"`+link.Secret+`","display_name":"Reviewer","protocol_version":3}`, "", nil, true, 200))
	notePath := base + "/history/notes"
	created := call("POST", notePath, `{"text":"original note","revision":1}`, "", reviewer, true, 201)
	var note struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &note); err != nil || note.ID == "" {
		t.Fatal("missing new signed-history note", err)
	}
	call("PATCH", notePath+"/"+note.ID, `{"text":"updated note","expected_version":1}`, "", reviewer, true, 200)
	return reviewer
}

func readSignedZIPMembers(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	members := make(map[string][]byte, len(archive.File))
	for _, file := range archive.File {
		if _, ok := members[file.Name]; ok {
			t.Fatal("duplicate ZIP member")
		}
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		members[file.Name] = body
	}
	return members
}

func checkSignedGroup(t *testing.T, raw []byte, public ed25519.PublicKey) {
	t.Helper()
	members := readSignedZIPMembers(t, raw)
	manifestRaw := members["manifest.json"]
	if !verifyRawSignature(manifestRaw, public, "potampad-classroom/v1/") {
		t.Fatal("manifest is not independently verifiable")
	}
	var manifest export.PackManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil || len(manifest.Rooms) != 2 || len(manifest.Members) != len(members)-1 {
		t.Fatal("unexpected signed manifest inventory", err)
	}
	for _, item := range manifest.Members {
		body, ok := members[item.Path]
		digest := sha256.Sum256(body)
		if !ok || int64(len(body)) != item.SizeBytes || hex.EncodeToString(digest[:]) != item.SHA256 {
			t.Fatal("manifest hash excludes final member bytes", item.Path)
		}
	}
	var edited bool
	for _, item := range manifest.Rooms {
		if item.Revision == 2 && item.ReviewSeq >= 2 {
			edited = true
		}
		body := members[item.Files.History]
		checkSignedHistory(t, body, public)
		var history struct {
			ExportedAt string `json:"exported_at"`
		}
		if err := json.Unmarshal(body, &history); err != nil || history.ExportedAt != manifest.AsOf {
			t.Fatal("signed history not bound to group snapshot time", err)
		}
	}
	if !edited {
		t.Fatal("edited room and note versions absent from signed group")
	}
	first := members[manifest.Rooms[0].Files.History]
	changed := bytes.Replace(first, []byte(`"format_version":2`), []byte(`"format_version":1`), 1)
	if verifyRawSignature(changed, public, "potampad-history/v1/") || !verifyRawSignature(members[manifest.Rooms[1].Files.History], public, "potampad-history/v1/") {
		t.Fatal("history signatures depend on ZIP membership or missed modification")
	}
}

func checkSignedHistory(t *testing.T, raw []byte, public ed25519.PublicKey) {
	t.Helper()
	assertHistorySchema(t, raw)
	if !verifyRawSignature(raw, public, "potampad-history/v1/") {
		t.Fatal("history is not independently verifiable")
	}
	assertRawReplay(t, raw)
}

func assertRawReplay(t *testing.T, raw []byte) {
	t.Helper()
	var document struct {
		Initial export.Document `json:"initial_document"`
		Final   export.Document `json:"final_document"`
		Events  []export.Event  `json:"events"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	units := utf16.Encode([]rune(document.Initial.Text))
	for _, event := range document.Events {
		for _, update := range event.Updates {
			for _, change := range slices.Backward(update.Changes) {
				prefix := append([]uint16(nil), units[:change.From]...)
				prefix = append(prefix, utf16.Encode([]rune(change.Insert))...)
				units = append(prefix, units[change.To:]...)
			}
		}
	}
	if string(utf16.Decode(units)) != document.Final.Text {
		t.Fatal("independent replay does not match signed final text")
	}
}

// Verify the production wire independently of the export package's writer.
func verifyRawSignature(raw []byte, public ed25519.PublicKey, domain string) bool {
	var object struct {
		Signature struct {
			Algorithm string `json:"alg"`
			KeyID     string `json:"kid"`
			Value     string `json:"value"`
		} `json:"signature"`
	}
	if json.Unmarshal(raw, &object) != nil || object.Signature.Algorithm != "Ed25519-SHA256" {
		return false
	}
	id := sha256.Sum256(public)
	kid := hex.EncodeToString(id[:])
	if object.Signature.KeyID != kid {
		return false
	}
	suffix := []byte(`,"signature":{"alg":"Ed25519-SHA256","kid":"` + kid + `","value":"` + object.Signature.Value + `"}}` + "\n")
	if !bytes.HasSuffix(raw, suffix) {
		return false
	}
	signature, err := base64.StdEncoding.Strict().DecodeString(object.Signature.Value)
	if err != nil {
		return false
	}
	hash := sha256.New()
	_, _ = io.WriteString(hash, domain+kid+"\n")
	_, _ = hash.Write(raw[:len(raw)-len(suffix)])
	_, _ = io.WriteString(hash, "}")
	return ed25519.Verify(public, hash.Sum(nil), signature)
}
