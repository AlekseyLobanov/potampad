package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const exportPageSize = 100

func (s *Rooms) ReadExport(ctx context.Context, actor collaboration.Actor) (_ export.Cut, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("export", time.Now(), &metricsErr)
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return export.Cut{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.reviewCut(ctx, tx, actor, nil)
	if err != nil {
		return export.Cut{}, err
	}
	cut, err := s.readExportCut(ctx, tx, state)
	if err != nil {
		return export.Cut{}, err
	}

	if err := tx.Commit(); err != nil {
		return export.Cut{}, fmt.Errorf("release history export snapshot: %w", err)
	}
	return cut, nil
}

func (s *Rooms) readExportCut(ctx context.Context, tx *sql.Tx, state historyCut) (export.Cut, error) {
	initial, err := reviewRevision(ctx, tx, state, 0, nil)
	if err != nil {
		return export.Cut{}, err
	}
	cut := makeExportCut(state, initial)
	if err := setReviewCut(ctx, tx, &state, nil); err != nil {
		return export.Cut{}, err
	}
	journal, err := readReviewNotes(ctx, tx, state)
	if err != nil {
		return export.Cut{}, err
	}
	review, err := projectReviewData(ctx, tx, state, journal)
	if err != nil {
		return export.Cut{}, err
	}
	cut.Boundary.ReviewSeq = state.review
	cut.Review = &export.ReviewData{ReviewData: review, NoteVersions: journal}
	cut.Participants, err = exportRoster(ctx, tx, state)
	if err != nil {
		return export.Cut{}, err
	}
	if err := exportEvents(ctx, tx, state, &cut); err != nil {
		return export.Cut{}, err
	}
	if err := exportGroups(ctx, tx, state, &cut); err != nil {
		return export.Cut{}, err
	}
	cut.Summary.ParticipantCount = len(cut.Participants)
	cut.Summary.RevisionCount = cut.Boundary.Revision
	cut.Summary.EventCount = cut.Boundary.EventSeq
	cut.Summary.NoteCount = len(review.Notes)
	if len(cut.Events) > 0 {
		cut.Summary.EventSpanMS = max(0, cut.Events[len(cut.Events)-1].RecordedAt.Sub(cut.Events[0].RecordedAt).Milliseconds())
	}
	if cut.StartedAt != nil && cut.ClosedAt != nil {
		duration := max(0, cut.ClosedAt.Sub(*cut.StartedAt).Milliseconds())
		cut.Summary.InterviewDurationMS = &duration
	}
	return cut, nil
}

func makeExportCut(state historyCut, initial collaboration.Document) export.Cut {
	head := state.state.Document
	policy := state.state.Policy
	metadata := settings.ProjectPolicy(policy, true)
	metadata["ttl_ms"] = policy.TTL.Milliseconds()
	metadata["analytics_version"] = policy.Analytics.Version
	metadata["reviewer_secret_length"] = policy.ReviewerSecretLength
	return export.Cut{
		ExportedAt: time.Now().UTC(), RoomID: state.state.Room.ID, Alias: state.state.Room.Alias,
		CreatedAt: state.state.Room.CreatedAt, StartedAt: state.state.InterviewStartedAt, ClosedAt: state.state.ClosedAt,
		Boundary: export.Boundary{EventSeq: state.event, Revision: state.revision, Status: state.state.Room.Status},
		Metadata: metadata,
		Initial:  export.Document{Revision: 0, Text: initial.Text, Language: initial.Language},
		Final:    export.Document{Revision: head.Revision, Text: head.Text, Language: head.Language},
		Events:   make([]export.Event, 0), Groups: make([]history.SealedGroup, 0),
	}
}

func exportRoster(ctx context.Context, tx *sql.Tx, cut historyCut) ([]export.Participant, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT p.id,p.initial_display_name FROM participants p WHERE p.room_id=$1 AND EXISTS(
 SELECT 1 FROM room_events e WHERE e.room_id=p.room_id AND e.participant_id=p.id AND e.seq<=$2)
ORDER BY p.id`, cut.state.Room.ID, cut.event)
	if err != nil {
		return nil, fmt.Errorf("select historical roster: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make([]export.Participant, 0)
	for rows.Next() {
		var participant export.Participant
		if err := rows.Scan(&participant.ID, &participant.InitialDisplayName); err != nil {
			return nil, fmt.Errorf("read historical participant: %w", err)
		}
		participant.DisplayNameAtCut = participant.InitialDisplayName
		result = append(result, participant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate historical roster: %w", err)
	}
	return result, nil
}

type exportProgress struct {
	event, revision int64
	language        string
	replay          *changeset.Replay
	roster          map[string]*export.Participant
}

func exportEvents(ctx context.Context, tx *sql.Tx, state historyCut, cut *export.Cut) error {
	// Build portable edits from canonical UTF-16 sections using one mutable
	// replay buffer across journal pages. Inserts own only their text, so small
	// edits cannot keep whole document versions alive. Rebuild UTF-8 once at the
	// end to verify the exact final document before writing the export.
	replay, err := changeset.NewReplay(cut.Initial.Text)
	if err != nil {
		return fmt.Errorf("initialize portable replay: %w", err)
	}
	progress := exportProgress{replay: replay, language: cut.Initial.Language, roster: make(map[string]*export.Participant, len(cut.Participants))}
	for i := range cut.Participants {
		participant := &cut.Participants[i]
		progress.roster[participant.ID] = participant
	}
	for progress.event < state.event {
		before := progress.event
		if err := exportEventPage(ctx, tx, state, cut, &progress); err != nil {
			return err
		}
		if progress.event == before {
			return fmt.Errorf("incomplete export journal: %w", errDatabase)
		}
	}
	if progress.revision != cut.Final.Revision || progress.replay.Text() != cut.Final.Text || progress.language != cut.Final.Language {
		return fmt.Errorf("portable replay disagrees with final document: %w", errDatabase)
	}
	return nil
}

func exportEventPage(ctx context.Context, tx *sql.Tx, state historyCut, cut *export.Cut, p *exportProgress) error {
	archive, err := loadEventArchive(ctx, tx, state.state.Room.Status == access.ClosedStatus,
		state.state.Room.ID, p.event+1, min(state.event, p.event+exportPageSize), archiveByEvent)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT seq,event_type,recorded_at,participant_id,actor_role_at_event,payload,archive_first
FROM room_events WHERE room_id=$1 AND seq>$2 AND seq<=$3 ORDER BY seq LIMIT $4`,
		state.state.Room.ID, p.event, state.event, exportPageSize)
	if err != nil {
		return fmt.Errorf("select export event page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		event, raw, err := scanExportEvent(rows, archive)
		if err != nil {
			return err
		}
		if event.Seq != p.event+1 {
			return fmt.Errorf("missing event in export: %w", errDatabase)
		}
		if err := p.apply(&event, raw); err != nil {
			return err
		}
		countExportEvent(&cut.Summary, event)
		// TODO: Bound memory for large exports while preserving the snapshot and replay checks.
		cut.Events = append(cut.Events, event)
		p.event = event.Seq
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate export event page: %w", err)
	}
	return nil
}

func countExportEvent(summary *export.Summary, event export.Event) {
	switch event.Type {
	case executionStarted:
		summary.ExecutionCount++
	case executionFinished:
		if payload, ok := event.Payload.(map[string]json.RawMessage); ok && string(payload["status"]) == `"completed"` {
			summary.CompletedExecutionCount++
		}
	case acceptedEditEvent:
		for _, update := range event.Updates {
			if update.InputKind == "paste" {
				summary.PasteCount++
			}
		}
	}
}

func scanExportEvent(rows *sql.Rows, archive eventArchive) (export.Event, []byte, error) {
	var event export.Event
	var stamp timestampValue
	var participant, role sql.NullString
	var raw []byte
	var first sql.NullInt64
	err := rows.Scan(&event.Seq, &event.Type, &stamp, &participant, &role, &raw, &first)
	if err != nil {
		return export.Event{}, nil, fmt.Errorf("scan export event: %w", err)
	}
	event.RecordedAt, event.ParticipantID, event.ActorRole = stamp.Time, participant.String, role.String
	raw, err = archive.payload(first, event.Seq, raw)
	return event, raw, err
}

func (p *exportProgress) apply(event *export.Event, raw []byte) error {
	if event.Type == acceptedEditEvent {
		return p.applyEdit(event, raw)
	}
	switch event.Type {
	case "room.created", "document.language_changed", "participant.renamed", "room.closed", executionChanged, executionStarted, executionFinished:
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("decode export metadata: %w", err)
		}
		projected, err := p.exportMetadata(event.Type, payload)
		if err != nil {
			return err
		}
		event.Payload = projected
	default:
		event.Type = "event.redacted"
		event.ParticipantID, event.ActorRole = "", ""
	}
	return nil
}

func (p *exportProgress) exportMetadata(kind string, source map[string]json.RawMessage) (any, error) {
	projected := make(map[string]json.RawMessage)
	switch kind {
	case "room.created":
		projected["initial_language"] = source["initial_language"]
	case "document.language_changed":
		if err := json.Unmarshal(source["language"], &p.language); err != nil {
			return nil, fmt.Errorf("decode exported language: %w", err)
		}
		projected["language"] = source["language"]
	case "participant.renamed":
		var id, name string
		if err := json.Unmarshal(source["participant_id"], &id); err != nil {
			return nil, fmt.Errorf("decode renamed participant: %w", err)
		}
		if err := json.Unmarshal(source["display_name"], &name); err != nil {
			return nil, fmt.Errorf("decode historical display name: %w", err)
		}
		if participant := p.roster[id]; participant != nil {
			participant.DisplayNameAtCut = name
		}
		projected["participant_id"], projected["display_name"] = source["participant_id"], source["display_name"]
	case executionChanged:
		projected["enabled"] = source["enabled"]
	case executionStarted:
		for _, key := range []string{"run_id", "participant_id", "client_id", "revision", "language", deadlineName} {
			projected[key] = source[key]
		}
	case executionFinished:
		for _, key := range []string{"run_id", "status", "stdout", "stderr", "duration_ms"} {
			projected[key] = source[key]
		}
	case "room.closed":
		if source["close_reason"] == nil && source["closed_by"] != nil && string(source["closed_by"]) != "null" {
			projected["close_reason"] = json.RawMessage(`"reviewer_closed"`)
		}
		for _, key := range []string{"room_id", "status", "closed_at", "closed_by", "close_reason", "final_revision", "final_event_seq"} {
			if value := source[key]; value != nil {
				projected[key] = value
			}
		}
	}
	return projected, nil
}

func (p *exportProgress) applyEdit(event *export.Event, raw []byte) error {
	var batch collaboration.CanonicalEdit
	if err := json.Unmarshal(raw, &batch); err != nil {
		return fmt.Errorf("decode exported editor batch: %w", err)
	}
	if batch.BaseRevision != p.revision || batch.LastRevision != p.revision+int64(len(batch.Updates)) {
		return fmt.Errorf("invalid export revision range: %w", errDatabase)
	}
	event.Updates = make([]export.Edit, 0, len(batch.Updates))
	for _, edit := range batch.Updates {
		portable, err := p.replay.Apply(edit.Changes)
		if err != nil {
			return fmt.Errorf("replay portable edit: %w", err)
		}
		p.revision++
		kind, source := edit.InputKind, "client"
		if kind == "" {
			kind, source = "unknown", "unspecified"
		}
		event.Updates = append(event.Updates, export.Edit{Revision: p.revision, Changes: portable, InputKind: kind, InputKindSource: source})
	}
	return nil
}

func exportGroups(ctx context.Context, tx *sql.Tx, state historyCut, cut *export.Cut) error {
	var after int64
	for {
		page, err := reviewGroups(ctx, tx, state, history.Query{After: after, Limit: exportPageSize})
		if err != nil {
			return err
		}
		cut.Groups = append(cut.Groups, page.Groups...)
		cut.Pending = page.Pending
		if !page.HasMore {
			return nil
		}
		after = page.NextAfterRevision
	}
}
