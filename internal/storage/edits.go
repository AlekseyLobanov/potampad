package storage

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf16"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

func (s *Rooms) CommitBatch(ctx context.Context, actor collaboration.Actor, batch collaboration.Batch) (_ collaboration.BatchResult, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("write", time.Now(), &metricsErr)
	}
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
	// Validation and duplicate lookup precede admission. Until commit, no
	// staged document, history or receipt changes are visible to other clients.
	if err := commitAdmittedBatch(tx, batch.Admit); err != nil {
		return collaboration.BatchResult{}, err
	}
	return collaboration.BatchResult{Receipt: receipt}, nil
}

func commitAdmittedBatch(tx *sql.Tx, admit collaboration.EditAdmission) error {
	committed := false
	if admit != nil {
		finish, err := admit()
		if err != nil {
			return err
		}
		defer func() { finish(committed) }()
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit accepted edit: %w", err)
	}
	committed = true
	return nil
}

func (s *Rooms) writeAccount(ctx context.Context, tx *sql.Tx, actor collaboration.Actor) (RoomAccess, error) {
	if _, err := s.roomForWrite(ctx, tx, actor.Alias); err != nil {
		return RoomAccess{}, err
	}
	account, err := s.sessionAccount(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return RoomAccess{}, err
	}
	if err := s.lockedAccountAccess(ctx, tx, account); err != nil {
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
	baseText, since, err := readRevisionAndSuffix(ctx, tx, state.Room.ID, false, base, revision)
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

func readRevisionAndSuffix(ctx context.Context, tx *sql.Tx, roomID string, closed bool, base, revision int64) (string, []collaboration.Update, error) {
	snap, text, err := readSnapshot(ctx, tx, roomID, base)
	if err != nil {
		return "", nil, err
	}
	suffix := make([]collaboration.Update, 0, revision-base)
	replay := editReplay{text: text, applied: snap, suffix: suffix}
	for replay.applied < revision {
		through := revision
		if closed {
			through = min(through, replay.applied+archiveReadRevisions)
		}
		if err := replay.read(ctx, tx, roomID, closed, base, through); err != nil {
			return "", nil, err
		}
	}
	return replay.text, replay.suffix, nil
}

type editReplay struct {
	text    string
	applied int64
	suffix  []collaboration.Update
}

func (r *editReplay) read(ctx context.Context, tx *sql.Tx, roomID string, closed bool, base, through int64) error {
	archive, err := loadEventArchive(ctx, tx, closed, roomID, r.applied, through, archiveByRevision)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT b.base_revision,b.client_id,e.seq,e.archive_first,e.payload->'updates'
FROM edit_batches b JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.last_revision>$2 AND b.base_revision<$3
ORDER BY b.base_revision`, roomID, r.applied, through)
	if err != nil {
		return fmt.Errorf("read canonical suffix: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var start, seq int64
		var first sql.NullInt64
		var client string
		var raw []byte
		if err := rows.Scan(&start, &client, &seq, &first, &raw); err != nil {
			return fmt.Errorf("read accepted edit batch: %w", err)
		}
		updates, err := readCanonicalUpdates(archive, first, seq, raw)
		if err != nil {
			return err
		}
		r.applied, r.text, r.suffix, err = applyRange(updates, client, start, r.applied, base, through, r.text, r.suffix)
		if err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate canonical suffix: %w", err)
	}
	if r.applied != through {
		return fmt.Errorf("incomplete canonical suffix: %w", errDatabase)
	}
	return nil
}

func readCanonicalUpdates(archive eventArchive, first sql.NullInt64, seq int64, raw []byte) ([]collaboration.Edit, error) {
	if first.Valid {
		payload, err := archive.payload(first, seq, raw)
		if err != nil {
			return nil, err
		}
		var event collaboration.CanonicalEdit
		if err := json.Unmarshal(payload, &event); err != nil {
			return nil, fmt.Errorf("decode archived edit batch: %w", err)
		}
		return event.Updates, nil
	}
	var updates []collaboration.Edit
	if err := json.Unmarshal(raw, &updates); err != nil {
		return nil, fmt.Errorf("decode accepted edit batch: %w", err)
	}
	return updates, nil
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
	if err := insertEditBatch(ctx, tx, state.Room.ID, batch, receipt, totals); err != nil {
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
			if err := s.appendEditSnapshot(ctx, tx, state.Room.ID, revision, text, now); err != nil {
				return "", editTotals{}, err
			}
		}
	}
	if err := s.persistHistory(ctx, tx, state.Room.ID, state.Policy, historyEdits); err != nil {
		return "", editTotals{}, err
	}
	measured := documentTotals(text)
	totals.units, totals.chars, totals.bytes, totals.lines = measured.units, measured.chars, measured.bytes, measured.lines
	return text, totals, nil
}

func (s *Rooms) appendEditSnapshot(ctx context.Context, tx *sql.Tx, room string, revision int64, text string, at time.Time) error {
	blob, err := s.snapshotCompression.compress(text)
	if err != nil {
		return err
	}
	if blob == nil {
		_, err = tx.ExecContext(ctx, `
INSERT INTO snapshots(room_id,revision,content,created_at) VALUES($1,$2,$3,$4)`, room, revision, text, s.timestamp(at))
	} else {
		_, err = tx.ExecContext(ctx, `
INSERT INTO snapshots(room_id,revision,content,created_at,archived_size,archived_content)
VALUES($1,$2,'',$3,$4,$5)`, room, revision, s.timestamp(at), len(text), blob)
	}
	if err != nil {
		return fmt.Errorf("save intermediate snapshot: %w", err)
	}
	return nil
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

func insertEditBatch(ctx context.Context, tx *sql.Tx, roomID string, batch collaboration.Batch, receipt collaboration.Receipt, totals editTotals) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO edit_batches(room_id,event_seq,client_id,batch_id,original_base_revision,base_revision,last_revision,
request_fingerprint,added_chars,deleted_chars,resulting_char_count,resulting_size_bytes)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, roomID, receipt.EventSeq, batch.ClientID, batch.BatchID,
		receipt.OriginalBaseRevision, receipt.BaseRevision, receipt.LastRevision,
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
