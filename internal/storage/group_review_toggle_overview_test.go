package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupReviewToggleOverview(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkReviewToggleOverview(t, driver) })
	}
}

func checkReviewToggleOverview(t *testing.T, driver string) {
	t.Helper()
	store, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) {
		policy := settings.DefaultExecutionPolicy()
		policy.EnabledByDefault = true
		policy.ReviewerCanToggle = true
		in.Policy.CodeExecution = &policy
	})
	f := operationFixture{store: store, group: group, actor: Principal{Kind: PrincipalAdmin}, worker: NewOperations(store, func() bool { return true })}
	unavailable := f.room(t, nil)
	policy := settings.DefaultExecutionPolicy()
	policy.EnabledByDefault = true
	policy.ReviewerCanToggle = false
	settingsPolicy := settings.DefaultPolicy()
	settingsPolicy.CodeExecution = &policy
	protected, err := store.CreateManagedRoom(t.Context(), f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Policy: settingsPolicy})
	if err != nil {
		t.Fatal(err)
	}
	scope := reviewTestScope(t, store, group.ID, GroupReviewLinkInput{Label: "reviewer"})
	node := NewRooms(store.driver, store.logger, store.db)
	cfg := cacheFixtureConfig(true)
	cfg.OverviewTTL = time.Minute
	for _, repo := range []*Rooms{store, node} {
		repo.ConfigureAnalyticsCache(cfg)
		assertReviewToggleRows(t, repo, scope, room.ID, unavailable.ID, protected.ID, false, true)
	}
	for _, action := range []GroupAction{{Action: operationAdmission, RoomID: room.ID, Enabled: new(false)}, {Action: "execution", RoomID: room.ID, Enabled: new(false)}} {
		op, err := store.StartGroupReviewAction(t.Context(), scope, newUUID(time.Now()), action)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 {
			t.Fatalf("toggle failed: %+v", got)
		}
	}
	for _, repo := range []*Rooms{store, node} {
		assertReviewToggleRows(t, repo, scope, room.ID, unavailable.ID, protected.ID, true, false)
		if stats := repo.AnalyticsCacheStats(); stats.Hits == 0 || stats.Builds != 1 {
			t.Fatalf("toggle values should remain fresh on cache hit: %+v", stats)
		}
	}
}

func assertReviewToggleRows(t *testing.T, store *Rooms, scope GroupReviewScope, roomID, unavailableID, protectedID string, locked, enabled bool) {
	t.Helper()
	got, err := store.ReviewGroupOverview(t.Context(), scope, "15m")
	if err != nil || len(got.Rows) != 3 {
		t.Fatalf("overview: %+v %v", got, err)
	}
	assertReviewActionSummary(t, store, got, locked, enabled)
	for _, row := range got.Rows {
		switch row.ID {
		case roomID:
			if row.AdmissionLocked != locked || row.ExecutionEnabled != enabled || !row.ExecutionAvailable || !row.ReviewerCanToggleExecution {
				t.Fatalf("toggleable room: %+v", row)
			}
		case unavailableID:
			if row.AdmissionLocked || row.ExecutionEnabled || row.ExecutionAvailable || row.ReviewerCanToggleExecution {
				t.Fatalf("room without execution: %+v", row)
			}
		case protectedID:
			if !row.ExecutionEnabled || !row.ExecutionAvailable || row.ReviewerCanToggleExecution {
				t.Fatalf("room with protected execution: %+v", row)
			}
		default:
			t.Fatalf("unknown room: %s", row.ID)
		}
	}
}

func assertReviewActionSummary(t *testing.T, store *Rooms, got GroupReviewOverview, locked, enabled bool) {
	t.Helper()
	wantExecution, wantAdmission := "on", "on"
	if !enabled {
		wantExecution = "off"
	}
	if locked {
		wantAdmission = "mixed"
	}
	if got.Actions != (GroupReviewActionSummary{OpenRooms: 3, ExecutionEligible: 1, Execution: wantExecution, Admission: wantAdmission}) {
		t.Fatalf("reviewer action summary: %+v", got.Actions)
	}
	admin, err := store.ReviewGroupPage(t.Context(), GroupReviewScope{GroupID: got.Group.ID}, GroupReviewPage{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	wantAdminExecution := "on"
	if !enabled {
		wantAdminExecution = "mixed"
	}
	if admin.Actions != (GroupReviewActionSummary{OpenRooms: 3, ExecutionEligible: 2, Execution: wantAdminExecution, Admission: wantAdmission}) {
		t.Fatalf("admin action summary: %+v", admin.Actions)
	}
}
