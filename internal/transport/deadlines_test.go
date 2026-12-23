package transport

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomDeadlineHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg, db := managementDatabase(t, driver)
			store := storage.NewRooms(driver, zap.NewNop(), db)
			room, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{Policy: settings.DefaultPolicy(), Notes: "private"})
			if err != nil {
				t.Fatal(err)
			}
			call := managementCallerFor(t, roomRouterForDatabase(t, cfg, db, true))
			admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
			tokenReply := call("POST", apiTokensPath, `{"label":"deadline"}`, "", admin, true, 201)
			var token struct{ Secret string }
			if err := json.Unmarshal(tokenReply.Body.Bytes(), &token); err != nil {
				t.Fatal(err)
			}
			path := managementRoomsPath + "/" + room.ID + "/close"
			call("POST", path, "", "", nil, true, 401)
			call("POST", path, "", "", admin, false, 403)
			result := call("POST", path, "", token.Secret, nil, true, 200)
			for _, want := range []string{`"close_reason":"api_closed"`, `"closed_by":null`, `"status":"closed"`} {
				if !strings.Contains(result.Body.String(), want) {
					t.Fatalf("missing %s: %s", want, result.Body)
				}
			}
			if strings.Contains(result.Body.String(), "private") {
				t.Fatal("private close response")
			}
			repeat := call("POST", managementRoomsPath+"/"+strings.ToUpper(room.ID)+"/close", "", "", admin, true, 200)
			if repeat.Body.String() != result.Body.String() {
				t.Fatalf("repeat changed %s vs %s", repeat.Body, result.Body)
			}
		})
	}
}

func TestClassroomDeadlineStreams(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, mode := range []string{"sse", "ws"} {
				t.Run(mode, func(t *testing.T) { checkSeatStream(t, driver, mode, true) })
			}
		})
	}
}
