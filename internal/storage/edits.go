package storage

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

func (s *Rooms) CommitBatch(ctx context.Context, actor collaboration.Actor, batch collaboration.Batch) (collaboration.BatchResult, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return collaboration.BatchResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return collaboration.BatchResult{}, err
	}
	floor, err := readClientFloor(ctx, tx, state, batch.ClientID)
	if err != nil {
		return collaboration.BatchResult{}, err
	}
	if batch.ProtocolVersion != floor.protocol {
		return collaboration.BatchResult{}, collaboration.ErrUpgradeRequired
	}
	if err := verifyProtocol(ctx, tx, state.Room.ID, floor.protocol); err != nil {
		return collaboration.BatchResult{}, err
	}
	if !validID(batch.BatchID) {
		return collaboration.BatchResult{}, collaboration.ErrInvalidRequest
	}
	existing, fingerprint, err := findReceipt(ctx, tx, state.Room.ID, batch.ClientID, batch.BatchID)
	if err == nil {
		if subtle.ConstantTimeCompare(fingerprint, batch.Fingerprint[:]) != 1 {
			return collaboration.BatchResult{}, collaboration.ErrIdempotencyConflict
		}
		return collaboration.BatchResult{Receipt: existing, Duplicate: true}, nil
	}
	if !errors.Is(err, collaboration.ErrMissingBatch) {
		return collaboration.BatchResult{}, err
	}
	if batch.BaseRevision < floor.revision {
		return collaboration.BatchResult{}, collaboration.ErrBeforeJoin
	}
	canonical, err := canonicalizeBatch(ctx, tx, state, batch)
	if err != nil {
		return collaboration.BatchResult{}, err
	}
	receipt, err := s.commitCanonical(ctx, tx, state, batch, canonical)
	if err != nil {
		return collaboration.BatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return collaboration.BatchResult{}, fmt.Errorf("commit accepted edit: %w", err)
	}
	return collaboration.BatchResult{Receipt: receipt}, nil
}

func (s *Rooms) writeAccount(ctx context.Context, tx *sql.Tx, actor collaboration.Actor) (RoomAccess, error) {
	if _, err := s.roomForWrite(ctx, tx, actor.Alias); err != nil {
		return RoomAccess{}, err
	}
	account, err := s.account(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return RoomAccess{}, err
	}
	if account.Room.Status != access.OpenStatus {
		return RoomAccess{}, access.ErrRoomClosed
	}
	if !account.Session.Rights.CanEdit {
		return RoomAccess{}, access.ErrClientForbidden
	}
	return account, nil
}

type clientFloor struct {
	revision, event int64
	protocol        int
}

func readClientFloor(ctx context.Context, db queryer, account RoomAccess, clientID string) (clientFloor, error) {
	if !validID(clientID) {
		return clientFloor{}, access.ErrClientForbidden
	}
	var floor clientFloor
	err := db.QueryRowContext(ctx, `
SELECT initial_revision,initial_event_seq,protocol_version FROM clients
WHERE room_id=$1 AND id=$2 AND participant_id=$3`, account.Room.ID, clientID, account.Session.ParticipantID).Scan(&floor.revision, &floor.event, &floor.protocol)
	if errors.Is(err, sql.ErrNoRows) {
		return clientFloor{}, access.ErrClientForbidden
	}
	if err != nil {
		return clientFloor{}, fmt.Errorf("read editor client floor: %w", err)
	}
	return floor, nil
}

func findReceipt(ctx context.Context, db queryer, roomID, clientID, batchID string) (collaboration.Receipt, []byte, error) {
	receipt := collaboration.Receipt{BatchID: batchID, ClientID: clientID}
	var fingerprint []byte
	err := db.QueryRowContext(ctx, `
SELECT original_base_revision,base_revision,last_revision,event_seq,request_fingerprint
FROM edit_batches WHERE room_id=$1 AND client_id=$2 AND batch_id=$3`, roomID, clientID, batchID).
		Scan(&receipt.OriginalBaseRevision, &receipt.BaseRevision, &receipt.LastRevision, &receipt.EventSeq, &fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return collaboration.Receipt{}, nil, collaboration.ErrMissingBatch
	}
	if err != nil {
		return collaboration.Receipt{}, nil, fmt.Errorf("read stored edit receipt: %w", err)
	}
	return receipt, fingerprint, nil
}

func canonicalizeBatch(ctx context.Context, tx *sql.Tx, state RoomAccess, batch collaboration.Batch) ([]collaboration.Edit, error) {
	if len(batch.Updates) > state.Policy.Sync.MaxBatchUpdates || batch.Size > state.Policy.Sync.MaxBatchBytes {
		return nil, collaboration.ErrBatchTooLarge
	}
	revision := state.Document.Revision
	base := batch.BaseRevision
	if base > revision || revision-base > collaboration.MaxRebaseRevisions {
		return nil, collaboration.ErrStaleRevision
	}
	if int64(len(batch.Updates)) > collaboration.MaxSequence-revision || state.Document.EventSeq == collaboration.MaxSequence {
		return nil, collaboration.ErrInvalidRequest
	}
	if batch.DeliveryHint != "" && batch.DeliveryHint != "live" && batch.DeliveryHint != "backlog" {
		return nil, collaboration.ErrInvalidRequest
	}
	if base == revision {
		return batch.Updates, nil
	}
	baseText, since, err := readRevisionAndSuffix(ctx, tx, state.Room.ID, base, revision)
	if err != nil {
		return nil, err
	}
	pending, err := validatePending(batch, baseText, state.Policy.MaxDocumentBytes)
	if err != nil {
		return nil, err
	}
	for _, update := range since {
		if update.ClientID == batch.ClientID {
			// A new batch cannot overlap this client's accepted prefix.
			// Same-ID retries were resolved before this step.
			return nil, collaboration.ErrStaleRevision
		}
	}
	accepted, err := collaboration.Accept(
		collaboration.Head{Text: state.Document.Text, Revision: revision},
		collaboration.Push{BaseRevision: base, Mode: collaboration.RebaseRevisions, Updates: pending},
		since,
	)
	if err != nil {
		return nil, fmt.Errorf("rebase editor batch: %w", err)
	}
	result := make([]collaboration.Edit, len(batch.Updates))
	copy(result, batch.Updates)
	for i, edit := range accepted.Updates {
		result[i].Changes = edit.Changes
	}
	return result, nil
}

func validatePending(batch collaboration.Batch, text string, limit int) ([]collaboration.Update, error) {
	pending := make([]collaboration.Update, len(batch.Updates))
	for i, edit := range batch.Updates {
		applied, err := applyEdit(text, edit, limit)
		if err != nil {
			return nil, err
		}
		text = applied.Text
		pending[i] = collaboration.Update{ClientID: batch.ClientID, Changes: edit.Changes}
	}
	return pending, nil
}

func readRevisionAndSuffix(ctx context.Context, tx *sql.Tx, roomID string, base, revision int64) (string, []collaboration.Update, error) {
	var snap int64
	var text string
	if err := tx.QueryRowContext(ctx, `
SELECT revision,content FROM snapshots WHERE room_id=$1 AND revision<=$2 ORDER BY revision DESC LIMIT 1`, roomID, base).
		Scan(&snap, &text); err != nil {
		return "", nil, fmt.Errorf("read base snapshot: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
SELECT base_revision,client_id,updates FROM edit_batches WHERE room_id=$1 AND last_revision>$2 AND base_revision<$3
ORDER BY base_revision`, roomID, snap, revision)
	if err != nil {
		return "", nil, fmt.Errorf("read canonical suffix: %w", err)
	}
	defer func() { _ = rows.Close() }()
	suffix := make([]collaboration.Update, 0, revision-base)
	applied := snap
	for rows.Next() {
		var start int64
		var client string
		var raw []byte
		if err := rows.Scan(&start, &client, &raw); err != nil {
			return "", nil, fmt.Errorf("read accepted edit batch: %w", err)
		}
		var updates []collaboration.Edit
		if err := json.Unmarshal(raw, &updates); err != nil {
			return "", nil, fmt.Errorf("decode accepted edit batch: %w", err)
		}
		applied, text, suffix, err = applyRange(updates, client, start, applied, base, revision, text, suffix)
		if err != nil {
			return "", nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, fmt.Errorf("iterate canonical suffix: %w", err)
	}
	if applied != revision {
		return "", nil, fmt.Errorf("incomplete canonical suffix: %w", errDatabase)
	}
	return text, suffix, nil
}

func applyRange(edits []collaboration.Edit, client string, start, applied, base, through int64, text string, suffix []collaboration.Update) (int64, string, []collaboration.Update, error) {
	for index, edit := range edits {
		rev := start + int64(index) + 1
		if rev > through {
			break
		}
		if rev <= applied {
			continue
		}
		if rev != applied+1 {
			return 0, "", nil, fmt.Errorf("missing canonical revision: %w", errDatabase)
		}
		if rev <= base {
			replayed, err := history.Replay(text, []json.RawMessage{edit.Changes})
			if err != nil {
				return 0, "", nil, fmt.Errorf("replay base text: %w", err)
			}
			text = replayed
		} else {
			suffix = append(suffix, collaboration.Update{ClientID: client, Changes: edit.Changes})
		}
		applied = rev
	}
	return applied, text, suffix, nil
}

type editTotals struct{ added, deleted, units, chars, bytes, lines int }

func (s *Rooms) commitCanonical(ctx context.Context, tx *sql.Tx, state RoomAccess, batch collaboration.Batch, canonical []collaboration.Edit) (collaboration.Receipt, error) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	base, eventSeq := state.Document.Revision, state.Document.EventSeq+1
	receipt := collaboration.Receipt{
		BatchID: batch.BatchID, ClientID: batch.ClientID, OriginalBaseRevision: batch.BaseRevision,
		BaseRevision: base, LastRevision: base + int64(len(canonical)), EventSeq: eventSeq,
	}
	text, totals, err := s.applyCanonical(ctx, tx, state, canonical, batch.ClientID, now)
	if err != nil {
		return collaboration.Receipt{}, err
	}
	event := collaboration.CanonicalEdit{
		BaseRevision: base, LastRevision: receipt.LastRevision, ClientID: batch.ClientID,
		ParticipantID: state.Session.ParticipantID, BatchID: batch.BatchID, Updates: canonical, DeliveryHint: batch.DeliveryHint,
	}
	if err := s.appendEvent(ctx, tx, state, eventSeq, acceptedEditEvent, event, now); err != nil {
		return collaboration.Receipt{}, err
	}
	if err := insertEditBatch(ctx, tx, state.Room.ID, batch, receipt, canonical, totals); err != nil {
		return collaboration.Receipt{}, err
	}
	if err := s.updateHead(ctx, tx, state.Room.ID, text, receipt, totals, now); err != nil {
		return collaboration.Receipt{}, err
	}
	return receipt, nil
}

func (s *Rooms) applyCanonical(ctx context.Context, tx *sql.Tx, state RoomAccess, edits []collaboration.Edit, clientID string, now time.Time) (string, editTotals, error) {
	var totals editTotals
	text := state.Document.Text
	interval := int64(state.Policy.History.SnapshotEveryRevisions)
	historyEdits := make([]history.Edit, 0, len(edits))
	for i, edit := range edits {
		result, err := applyEdit(text, edit, state.Policy.MaxDocumentBytes)
		if err != nil {
			return "", editTotals{}, err
		}
		text = result.Text
		totals.added += result.Added
		totals.deleted += result.Deleted
		revision := state.Document.Revision + int64(i) + 1
		historyEdits = append(historyEdits, editForHistory(result, edit, revision, state.Session.ParticipantID, clientID, now))
		if revision%interval == 0 {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO snapshots(room_id,revision,content,created_at) VALUES($1,$2,$3,$4)`,
				state.Room.ID, revision, text, s.timestamp(now)); err != nil {
				return "", editTotals{}, fmt.Errorf("save intermediate snapshot: %w", err)
			}
		}
	}
	if err := s.persistHistory(ctx, tx, state.Room.ID, state.Policy, historyEdits); err != nil {
		return "", editTotals{}, err
	}
	for _, r := range text {
		totals.units += utf16.RuneLen(r)
	}
	totals.chars = utf8.RuneCountInString(text)
	totals.bytes = len(text)
	totals.lines = strings.Count(text, "\n") + 1
	return text, totals, nil
}

func editForHistory(result changeset.Result, edit collaboration.Edit, revision int64, participant, client string, now time.Time) history.Edit {
	historyEdit := history.Edit{
		Revision: revision, Participant: participant, Client: client, At: now, InputKind: edit.InputKind,
		Added: result.Added, Deleted: result.Deleted,
	}
	if len(result.Portable) == 1 {
		change := result.Portable[0]
		historyEdit.Single = true
		historyEdit.From, historyEdit.To = change.From, change.To
		for _, r := range change.Insert {
			historyEdit.InsertedUnits += utf16.RuneLen(r)
		}
	}
	return historyEdit
}

func applyEdit(text string, edit collaboration.Edit, limit int) (changeset.Result, error) {
	switch edit.InputKind {
	case "", "typing", "paste", "drop", "completion", "undo", "redo", "ime", "unknown":
	default:
		return changeset.Result{}, collaboration.ErrInvalidRequest
	}
	if elapsed := edit.ClientElapsedMS; elapsed != nil && (*elapsed < 0 || *elapsed > collaboration.MaxSequence) {
		return changeset.Result{}, collaboration.ErrInvalidRequest
	}
	result, err := changeset.Apply(text, edit.Changes)
	if err != nil {
		return changeset.Result{}, fmt.Errorf("%w: %w", collaboration.ErrInvalidChanges, err)
	}
	if len(result.Text) > limit {
		return changeset.Result{}, collaboration.ErrDocumentTooLarge
	}
	return result, nil
}

func insertEditBatch(ctx context.Context, tx *sql.Tx, roomID string, batch collaboration.Batch, receipt collaboration.Receipt, canonical []collaboration.Edit, totals editTotals) error {
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return fmt.Errorf("encode authoritative updates: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO edit_batches(room_id,event_seq,client_id,batch_id,original_base_revision,base_revision,last_revision,
updates,request_fingerprint,added_chars,deleted_chars,resulting_char_count,resulting_size_bytes)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, roomID, receipt.EventSeq, batch.ClientID, batch.BatchID,
		receipt.OriginalBaseRevision, receipt.BaseRevision, receipt.LastRevision, string(encoded),
		batch.Fingerprint[:], totals.added, totals.deleted, totals.chars, totals.bytes); err != nil {
		return fmt.Errorf("insert accepted editor batch: %w", err)
	}
	return nil
}

func (s *Rooms) updateHead(ctx context.Context, tx *sql.Tx, roomID, text string, receipt collaboration.Receipt, totals editTotals, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE document_heads SET revision=$2,event_seq=$3,content=$4,length_utf16=$5,char_count=$6,size_bytes=$7,line_count=$8
WHERE room_id=$1`, roomID, receipt.LastRevision, receipt.EventSeq, text, totals.units, totals.chars, totals.bytes, totals.lines); err != nil {
		return fmt.Errorf("advance canonical document head: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE rooms SET last_activity_at=$2 WHERE id=$1", roomID, s.timestamp(now)); err != nil {
		return fmt.Errorf("record edit activity: %w", err)
	}
	return nil
}
