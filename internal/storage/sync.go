package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func (s *Rooms) beginRead(ctx context.Context) (*sql.Tx, error) {
	options := &sql.TxOptions{ReadOnly: true}
	if s.driver != sqliteDriver {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("begin consistent room read: %w", err)
	}
	return tx, nil
}

func (s *Rooms) readAccount(ctx context.Context, db queryer, actor collaboration.Actor) (RoomAccess, error) {
	account, err := s.account(ctx, db, actor.Alias, actor.Token)
	if err != nil {
		return RoomAccess{}, err
	}
	if account.Room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
		return RoomAccess{}, access.ErrRoomClosed
	}
	return account, nil
}

func (s *Rooms) ReadReceipt(ctx context.Context, actor collaboration.Actor, clientID, batchID string) (collaboration.Receipt, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return collaboration.Receipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return collaboration.Receipt{}, err
	}
	if _, err := readClientFloor(ctx, tx, state, clientID); err != nil {
		return collaboration.Receipt{}, err
	}
	if !validID(batchID) {
		return collaboration.Receipt{}, collaboration.ErrMissingBatch
	}
	receipt, _, err := findReceipt(ctx, tx, state.Room.ID, clientID, batchID)
	return receipt, err
}

func (s *Rooms) ReadSync(ctx context.Context, actor collaboration.Actor, clientID string, after int64, limit int) (_ collaboration.SyncPage, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("read", time.Now(), &metricsErr)
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return collaboration.SyncPage{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return collaboration.SyncPage{}, err
	}
	floor, err := readClientFloor(ctx, tx, state, clientID)
	if err != nil {
		return collaboration.SyncPage{}, err
	}
	if after < floor.event {
		return collaboration.SyncPage{}, collaboration.ErrBeforeJoin
	}
	if after > state.Document.EventSeq {
		return collaboration.SyncPage{}, collaboration.ErrInvalidCursor
	}
	if err := verifyProtocol(ctx, tx, state.Room.ID, floor.protocol); err != nil {
		return collaboration.SyncPage{}, err
	}
	page, err := readSyncEvents(ctx, tx, state, after, limit)
	page.ProtocolVersion = floor.protocol
	for i := range page.Events {
		page.Events[i].ProtocolVersion = floor.protocol
	}
	return page, err
}

func readSyncEvents(ctx context.Context, tx *sql.Tx, state RoomAccess, after int64, limit int) (collaboration.SyncPage, error) {
	page := collaboration.SyncPage{
		TrackConnection: state.Policy.ContextTrackingEnabled && state.Session.Role == access.Participant && state.Room.Status == access.OpenStatus,
		HeadRevision:    state.Document.Revision, HeadEventSeq: state.Document.EventSeq,
		NextEventSeq: after, Events: make([]collaboration.Event, 0, limit),
	}
	archive, err := loadEventArchive(ctx, tx, state.Room.Status == access.ClosedStatus,
		state.Room.ID, after+1, min(state.Document.EventSeq, after+int64(limit)), archiveByEvent)
	if err != nil {
		return collaboration.SyncPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT seq,event_type,recorded_at,payload,archive_first FROM room_events WHERE room_id=$1 AND seq>$2 AND seq<=$3
ORDER BY seq LIMIT $4`, state.Room.ID, after, state.Document.EventSeq, limit)
	if err != nil {
		return collaboration.SyncPage{}, fmt.Errorf("select ordered events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		event, err := readEvent(rows, state.Session.Rights.CanReview, archive)
		if err != nil {
			return collaboration.SyncPage{}, err
		}
		if event.EventSeq != page.NextEventSeq+1 {
			return collaboration.SyncPage{}, fmt.Errorf("missing event in journal: %w", errDatabase)
		}
		page.Events = append(page.Events, event)
		page.NextEventSeq = event.EventSeq
	}
	if err := rows.Err(); err != nil {
		return collaboration.SyncPage{}, fmt.Errorf("iterate ordered events: %w", err)
	}
	page.HasMore = page.NextEventSeq < page.HeadEventSeq
	return page, projectStartAuthors(ctx, tx, state.Room.ID, page.Events)
}

const acceptedEditEvent = "edit.accepted"

func readEvent(rows *sql.Rows, review bool, archive eventArchive) (collaboration.Event, error) {
	event := collaboration.Event{ProtocolVersion: collaboration.LegacyProtocol}
	var stamp timestampValue
	var payload []byte
	var first sql.NullInt64
	if err := rows.Scan(&event.EventSeq, &event.Type, &stamp, &payload, &first); err != nil {
		return collaboration.Event{}, fmt.Errorf("read durable event: %w", err)
	}
	payload, err := archive.payload(first, event.EventSeq, payload)
	if err != nil {
		return collaboration.Event{}, err
	}
	event.RecordedAt, event.Payload = stamp.Time, payload
	if !review && event.Type == acceptedEditEvent {
		var edit collaboration.CanonicalEdit
		if err := json.Unmarshal(payload, &edit); err != nil {
			return collaboration.Event{}, fmt.Errorf("decode edit event projection: %w", err)
		}
		for i, op := range edit.Updates {
			edit.Updates[i] = collaboration.Edit{Changes: op.Changes}
		}
		edit.DeliveryHint = ""
		projected, err := json.Marshal(edit)
		if err != nil {
			return collaboration.Event{}, fmt.Errorf("encode participant edit event: %w", err)
		}
		event.Payload = projected
	}
	return event, nil
}

func (s *Rooms) ReadDocument(ctx context.Context, actor collaboration.Actor) (collaboration.Document, error) {
	state, err := s.readAccount(ctx, s.db, actor)
	if err != nil {
		return collaboration.Document{}, err
	}
	return state.Document, nil
}

func (s *Rooms) ChangeLanguage(ctx context.Context, actor collaboration.Actor, language string, expected int64) (collaboration.Document, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return collaboration.Document{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return collaboration.Document{}, err
	}
	if state.Document.EventSeq != expected {
		return collaboration.Document{}, collaboration.ErrStateConflict
	}
	if language != pythonLanguage {
		pinned, prelude, postlude, err := readPinned(ctx, tx, state.Room.ID)
		if err != nil {
			return collaboration.Document{}, err
		}
		if pinned != nil || prelude != "" || postlude != "" {
			return collaboration.Document{}, ErrLanguageLocked
		}
	}
	if !slices.Contains(state.Policy.AllowedLanguages, language) {
		return collaboration.Document{}, collaboration.ErrInvalidMetadata
	}
	if state.Document.Language == language {
		return state.Document, nil
	}
	state.Document.Language = language
	seq, err := s.commitMetadata(ctx, tx, state, "document.language_changed", map[string]string{"language": language})
	if err != nil {
		return collaboration.Document{}, err
	}
	state.Document.EventSeq = seq
	return state.Document, nil
}

func (s *Rooms) RenameParticipant(ctx context.Context, actor collaboration.Actor, name string) (collaboration.RenameResult, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return collaboration.RenameResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return collaboration.RenameResult{}, err
	}
	if state.Session.DisplayName == name {
		return collaboration.RenameResult{DisplayName: name, EventSeq: state.Document.EventSeq, ParticipantID: state.Session.ParticipantID}, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE participants SET display_name=$3 WHERE room_id=$1 AND id=$2",
		state.Room.ID, state.Session.ParticipantID, name); err != nil {
		return collaboration.RenameResult{}, fmt.Errorf("rename participant row: %w", err)
	}
	seq, err := s.commitMetadata(ctx, tx, state, "participant.renamed",
		map[string]string{"participant_id": state.Session.ParticipantID, "display_name": name})
	if err != nil {
		return collaboration.RenameResult{}, err
	}
	return collaboration.RenameResult{DisplayName: name, EventSeq: seq, ParticipantID: state.Session.ParticipantID}, nil
}

func (s *Rooms) commitMetadata(ctx context.Context, tx *sql.Tx, state RoomAccess, kind string, payload any) (int64, error) {
	if state.Document.EventSeq == collaboration.MaxSequence {
		return 0, collaboration.ErrInvalidRequest
	}
	seq := state.Document.EventSeq + 1
	if err := s.appendEvent(ctx, tx, state, seq, kind, payload, time.Now()); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE document_heads SET language=$2,event_seq=$3 WHERE room_id=$1",
		state.Room.ID, state.Document.Language, seq); err != nil {
		return 0, fmt.Errorf("advance document metadata: %w", err)
	}
	if err := s.touchRoom(ctx, tx, state.Room.ID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit room metadata: %w", err)
	}
	return seq, nil
}

func (s *Rooms) appendEvent(ctx context.Context, tx *sql.Tx, state RoomAccess, seq int64, kind string, payload any, at time.Time) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode durable event: %w", err)
	}
	var participant, role any
	if state.Session.ParticipantID != "" {
		participant, role = state.Session.ParticipantID, state.Session.Role
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO room_events(room_id,seq,event_type,participant_id,actor_role_at_event,recorded_at,payload)
VALUES($1,$2,$3,$4,$5,$6,$7)`, state.Room.ID, seq, kind, participant, role, s.timestamp(at), string(encoded)); err != nil {
		return fmt.Errorf("insert durable event: %w", err)
	}
	return nil
}
