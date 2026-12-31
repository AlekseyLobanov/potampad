package transport

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

func TestHistorySignatureProtectedFields(t *testing.T) {
	public := signingEnvironment(t)
	cfg := roomTestConfig(t)
	cut := protectedHistoryCut()
	var signed bytes.Buffer
	if err := export.Write(t.Context(), &signed, cut, cfg.HistorySigner()); err != nil {
		t.Fatal(err)
	}
	if !verifyRawSignature(signed.Bytes(), public, "potampad-history/v1/") {
		t.Fatal("original signature did not verify")
	}
	// This edit is overwritten by a later edit. Tampering with it still changes
	// the history even though both versions independently replay to the same final code.
	mutations := map[string][2]string{
		"room alias":       {`"alias":"signed-room"`, `"alias":"other-room"`},
		"created":          {`"created_at":"2026-12-20T14:00:00Z"`, `"created_at":"2026-12-20T13:00:00Z"`},
		"started":          {`"started_at":"2026-12-20T14:01:00Z"`, `"started_at":"2026-12-20T13:01:00Z"`},
		"closed":           {`"closed_at":"2026-12-20T14:10:00Z"`, `"closed_at":"2026-12-20T13:10:00Z"`},
		"snapshot":         {`"exported_at":"2026-12-20T14:11:00Z"`, `"exported_at":"2026-12-20T13:11:00Z"`},
		"event boundary":   {`"through_event_seq":6`, `"through_event_seq":7`},
		"revision cut":     {`"through_revision":2`, `"through_revision":3`},
		"review boundary":  {`"through_review_seq":2`, `"through_review_seq":3`},
		"room status":      {`"room_status_at_cut":"closed"`, `"room_status_at_cut":"open"`},
		"initial name":     {`"initial_display_name":"Original"`, `"initial_display_name":"Other"`},
		"final name":       {`"display_name_at_cut":"Renamed"`, `"display_name_at_cut":"Other"`},
		"participant ID":   {`"id":"actor-one"`, `"id":"actor-two"`},
		"rename":           {`"display_name":"Renamed"`, `"display_name":"Other"`},
		"event actor":      {`"participant_id":"actor-one"`, `"participant_id":"actor-two"`},
		"event role":       {`"actor_role":"participant"`, `"actor_role":"reviewer"`},
		"event seq":        {`"seq":2`, `"seq":7`},
		"event time":       {`"recorded_at":"2026-12-20T14:02:00Z"`, `"recorded_at":"2026-12-20T14:02:01Z"`},
		"event type":       {`"type":"participant.renamed"`, `"type":"event.redacted"`},
		"initial text":     {`"text":"base"`, `"text":"fake"`},
		"final text":       {`"text":"final"`, `"text":"fake"`},
		"initial language": {`"language":"python"`, `"language":"java"`},
		"final language":   {`"language":"go"`, `"language":"java"`},
		"change range":     {`"from":0`, `"from":1`},
		"change text":      {`"insert":"temp"`, `"insert":"fake"`},
		"input kind":       {`"input_kind":"paste"`, `"input_kind":"typing"`},
		"run start":        {`"run_id":"run-one"`, `"run_id":"run-two"`},
		"run output":       {`"stdout":"output"`, `"stdout":"altered"`},
		"run error":        {`"stderr":"warning"`, `"stderr":"altered"`},
		"run result":       {`"status":"completed"`, `"status":"error"`},
		"run duration":     {`"duration_ms":42`, `"duration_ms":43`},
		"note original":    {`"text":"first-note"`, `"text":"altered"`},
		"note latest":      {`"text":"second-note"`, `"text":"altered"`},
		"note author":      {`"author_name":"Reviewer"`, `"author_name":"Other"`},
		"note editor":      {`"editor_id":"reviewer-two"`, `"editor_id":"reviewer-three"`},
		"note anchor":      {`"anchor_at":"2026-12-20T14:03:00Z"`, `"anchor_at":"2026-12-20T13:03:00Z"`},
		"summary":          {`"paste_count":1`, `"paste_count":2`},
		"policy":           {`"analytics_version":"heuristics.v1"`, `"analytics_version":"heuristics.v2"`},
		"group":            {`"type":"typing"`, `"type":"paste"`},
	}
	for name, replace := range mutations {
		t.Run(name, func(t *testing.T) {
			before, after := []byte(replace[0]), []byte(replace[1])
			if !bytes.Contains(signed.Bytes(), before) {
				t.Fatal("mutation target missing")
			}
			changed := bytes.Replace(signed.Bytes(), before, after, 1)
			if !json.Valid(changed) || verifyRawSignature(changed, public, "potampad-history/v1/") {
				t.Fatal("mutated signed field accepted")
			}
			if name == "change text" {
				assertRawReplay(t, changed)
			}
		})
	}
	if verifyRawSignature(signed.Bytes(), public, "potampad-classroom/v1/") {
		t.Fatal("history signature reused across domains")
	}
}

func protectedHistoryCut() export.Cut {
	created := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return created.Add(time.Duration(minute) * time.Minute) }
	started, closed := at(1), at(10)
	first := history.ReviewNote{ID: "note-one", Version: 1, Seq: 1, Revision: 1, Event: 2, AnchorAt: at(3), RecordedAt: at(4), Author: "reviewer-one", AuthorName: "Reviewer", Editor: "reviewer-one", EditorName: "Reviewer", Text: "first-note"}
	second := first
	second.Version, second.Seq, second.RecordedAt, second.Editor, second.EditorName, second.Text, second.Before = 2, 2, at(7), "reviewer-two", "Second reviewer", "second-note", first.Text
	group := history.GroupSummary{FirstRevision: 1, LastRevision: 2, Type: "typing", Author: "actor-one", StartedAt: at(2)}
	review := history.ReviewData{Event: 6, Review: 2, Notes: []history.ReviewNote{second}, Changes: []history.ReviewNote{second}}
	return export.Cut{
		Alias: "signed-room", ExportedAt: at(11), CreatedAt: created, StartedAt: &started, ClosedAt: &closed,
		Boundary: export.Boundary{EventSeq: 6, ReviewSeq: 2, Revision: 2, Status: "closed"},
		Metadata: map[string]any{"analytics_version": "heuristics.v1"},
		Initial:  export.Document{Language: "python", Text: "base"}, Final: export.Document{Revision: 2, Language: "go", Text: "final"},
		Participants: []export.Participant{{ID: "actor-one", InitialDisplayName: "Original", DisplayNameAtCut: "Renamed"}},
		Events: []export.Event{
			{Seq: 1, Type: "edit.accepted", RecordedAt: at(2), ParticipantID: "actor-one", ActorRole: "participant", Updates: []export.Edit{{Revision: 1, Changes: []changeset.PortableChange{{From: 0, To: 4, Insert: "temp"}}, InputKind: "paste", InputKindSource: "client"}}},
			{Seq: 2, Type: "participant.renamed", RecordedAt: at(3), ParticipantID: "actor-one", ActorRole: "participant", Payload: map[string]any{"participant_id": "actor-one", "display_name": "Renamed"}},
			{Seq: 3, Type: "edit.accepted", RecordedAt: at(4), ParticipantID: "actor-one", ActorRole: "participant", Updates: []export.Edit{{Revision: 2, Changes: []changeset.PortableChange{{From: 0, To: 4, Insert: "final"}}, InputKind: "typing", InputKindSource: "client"}}},
			{Seq: 4, Type: "document.language_changed", RecordedAt: at(5), ParticipantID: "actor-one", Payload: map[string]any{"language": "go"}},
			{Seq: 5, Type: "execution.started", RecordedAt: at(6), ParticipantID: "actor-one", Payload: map[string]any{"run_id": "run-one", "language": "go", "revision": 2}},
			{Seq: 6, Type: "execution.finished", RecordedAt: at(8), ParticipantID: "actor-one", Payload: map[string]any{"run_id": "run-one", "stdout": "output", "stderr": "warning", "status": "completed", "duration_ms": 42}},
		},
		Groups:  []history.SealedGroup{{GroupSummary: group, EndedAt: at(3)}},
		Review:  &export.ReviewData{ReviewData: review, NoteVersions: []history.ReviewNote{first, second}},
		Summary: export.Summary{ParticipantCount: 1, RevisionCount: 2, EventCount: 6, ExecutionCount: 1, CompletedExecutionCount: 1, PasteCount: 1, NoteCount: 1, EventSpanMS: 360000},
	}
}
