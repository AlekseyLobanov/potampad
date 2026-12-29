package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const connectionGap = 2 * time.Second

type contextSubject struct {
	room, client, participant, name string
}

type contextChange struct {
	kind    string
	source  string
	active  bool
	initial bool
	at      time.Time
}

func (s *Rooms) RecordContext(ctx context.Context, actor collaboration.Actor, signal history.ContextSignal) error {
	if !validID(signal.ClientID) || signal.Sequence < 1 || signal.Sequence > collaboration.MaxSequence {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	account, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return err
	}
	if !account.Policy.ContextTrackingEnabled || account.Session.Role != access.Participant {
		return access.ErrClientForbidden
	}
	if _, err := readClientFloor(ctx, tx, account, signal.ClientID); err != nil {
		return err
	}
	previous, err := advanceContextSignal(ctx, tx, account.Room.ID, signal)
	if err != nil || previous >= signal.Sequence {
		return err
	}
	signal.Initial = signal.Initial || signal.Sequence > previous+1
	subject := contextSubject{account.Room.ID, signal.ClientID, account.Session.ParticipantID, account.Session.DisplayName}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, change := range []contextChange{
		{"page_hidden", "browser", signal.Hidden, signal.Initial, now},
		{"window_unfocused", "browser", signal.Unfocused, signal.Initial, now},
	} {
		if err := s.applyContextChange(ctx, tx, subject, change); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit browser context signal: %w", err)
	}
	return nil
}

func advanceContextSignal(ctx context.Context, tx *sql.Tx, roomID string, signal history.ContextSignal) (int64, error) {
	var previous int64
	if err := tx.QueryRowContext(ctx, "SELECT context_signal_seq FROM clients WHERE room_id=$1 AND id=$2",
		roomID, signal.ClientID).Scan(&previous); err != nil {
		return 0, fmt.Errorf("read previous context signal: %w", err)
	}
	if signal.Sequence > previous {
		if _, err := tx.ExecContext(ctx, "UPDATE clients SET context_signal_seq=$1 WHERE room_id=$2 AND id=$3",
			signal.Sequence, roomID, signal.ClientID); err != nil {
			return 0, fmt.Errorf("advance context signal sequence: %w", err)
		}
	}
	return previous, nil
}

func (s *Rooms) applyContextChange(ctx context.Context, tx *sql.Tx, subject contextSubject, change contextChange) error {
	var id string
	var began timestampValue
	var startSeq sql.NullInt64
	err := tx.QueryRowContext(ctx, `
SELECT id,observed_at,start_seq FROM review_intervals WHERE room_id=$1 AND client_id=$2 AND kind=$3 AND end_seq IS NULL`,
		subject.room, subject.client, change.kind).Scan(&id, &began, &startSeq)
	if errors.Is(err, sql.ErrNoRows) {
		if !change.active {
			return nil
		}
		return s.startContextChange(ctx, tx, subject, change)
	}
	if err != nil {
		return fmt.Errorf("read open context interval: %w", err)
	}
	if change.active || change.at.Before(began.Time) {
		return nil
	}
	return s.finishContextChange(ctx, tx, subject.room, id, began.Time, startSeq, change)
}

func (s *Rooms) startContextChange(ctx context.Context, tx *sql.Tx, subject contextSubject, change contextChange) error {
	var seq, start any
	if !change.initial {
		start = s.timestamp(change.at)
	}
	if change.source != "server" {
		var err error
		seq, err = nextReviewSeq(ctx, tx, subject.room)
		if err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,start_seq)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, subject.room, newUUID(change.at), subject.client, subject.participant,
		subject.name, change.kind, change.source, s.timestamp(change.at), start, seq)
	if err != nil {
		return fmt.Errorf("insert context interval: %w", err)
	}
	return nil
}

func (s *Rooms) finishContextChange(ctx context.Context, tx *sql.Tx, roomID, id string, began time.Time, startSeq sql.NullInt64, change contextChange) error {
	if !startSeq.Valid && change.at.Sub(began) < connectionGap {
		if _, err := tx.ExecContext(ctx, "DELETE FROM review_intervals WHERE room_id=$1 AND id=$2", roomID, id); err != nil {
			return fmt.Errorf("discard short connection change: %w", err)
		}
		return nil
	}
	seq, err := nextReviewSeq(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if !startSeq.Valid {
		startSeq = sql.NullInt64{Int64: seq, Valid: true}
	}
	var ended any
	if !change.initial {
		ended = s.timestamp(change.at)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE review_intervals SET start_seq=$1,end_seq=$2,ended_at=$3 WHERE room_id=$4 AND id=$5`,
		startSeq, seq, ended, roomID, id); err != nil {
		return fmt.Errorf("close context interval: %w", err)
	}
	return nil
}

// ObserveRoomConnection records a server-observed loss or recovery of an admitted sync instance.
func (s *Rooms) ObserveRoomConnection(ctx context.Context, alias, clientID string, connected bool, now time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, alias)
	if errors.Is(err, ErrRoomNotFound) || (err == nil && room.Status != access.OpenStatus) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return err
	}
	if err := s.closeExpiredLocked(ctx, tx, state); err != nil {
		if errors.Is(err, access.ErrRoomClosed) {
			return nil
		}
		return err
	}
	subject := contextSubject{room: room.ID, client: clientID}
	var raw []byte
	err = tx.QueryRowContext(ctx, `
SELECT p.id,p.display_name,s.policy_json FROM clients c
JOIN participants p ON p.room_id=c.room_id AND p.id=c.participant_id
JOIN room_settings s ON s.room_id=c.room_id
WHERE c.room_id=$1 AND c.id=$2 AND p.role='participant'`, room.ID, clientID).Scan(&subject.participant, &subject.name, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read context participant: %w", err)
	}
	var policy settings.Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return fmt.Errorf("decode context policy: %w", err)
	}
	if !policy.ContextTrackingEnabled {
		return nil
	}
	result, err := tx.ExecContext(ctx, `
UPDATE clients SET context_connection_at=$1 WHERE id=$2 AND room_id=$3
AND (context_connection_at IS NULL OR context_connection_at<$1)`, s.timestamp(now), clientID, room.ID)
	if err != nil {
		return fmt.Errorf("record connection observation time: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count connection observations: %w", err)
	}
	if updated == 0 {
		return nil
	}
	if err := s.applyContextChange(ctx, tx, subject, contextChange{
		kind: "room_connection_lost", source: "server", active: !connected, at: now,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit room connection observation: %w", err)
	}
	return nil
}

// The same interval end expression is shared by the exact historical cut and the current
// overview. Old End Room writes omitted ended_at; a finished server disconnect
// with no end identifies that closure group by its end_seq. Earlier unknown
// browser endings are not extended to closure. The final event must be visible.
const (
	contextIntervalEndPrefix = `COALESCE(i.ended_at, CASE WHEN `
	contextIntervalEndSuffix = ` AND EXISTS (
		SELECT 1 FROM review_intervals witness WHERE witness.room_id=i.room_id
		AND witness.end_seq=i.end_seq AND witness.kind='room_connection_lost'
		AND witness.source='server' AND witness.ended_at IS NULL
	) THEN r.closed_at END)`
	contextIntervalEndCurrentSQL = contextIntervalEndPrefix + "r.final_event_seq IS NOT NULL" + contextIntervalEndSuffix
	contextIntervalEndHistorySQL = contextIntervalEndPrefix + "r.final_event_seq<=$3" + contextIntervalEndSuffix
)

func readReviewIntervals(ctx context.Context, tx *sql.Tx, cut historyCut) ([]history.ContextInterval, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT i.id,i.client_id,i.participant_id,i.display_name,i.kind,i.source,i.observed_at,i.started_at,
       CASE WHEN i.end_seq<=$2 THEN `+contextIntervalEndHistorySQL+` END,
       i.end_seq IS NOT NULL AND i.end_seq<=$2,i.start_seq
FROM review_intervals i JOIN rooms r ON r.id=i.room_id
WHERE i.room_id=$1 AND i.start_seq<=$2 ORDER BY i.start_seq,i.id`, cut.state.Room.ID, cut.review, cut.event)
	if err != nil {
		return nil, fmt.Errorf("read context intervals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []history.ContextInterval{}
	for rows.Next() {
		var interval history.ContextInterval
		var observed timestampValue
		var start, end *timestampValue
		if err := rows.Scan(&interval.ID, &interval.ClientID, &interval.Participant, &interval.DisplayName, &interval.Kind, &interval.Source,
			&observed, &start, &end, &interval.Finished, &interval.Seq); err != nil {
			return nil, fmt.Errorf("scan context interval: %w", err)
		}
		interval.ObservedAt = observed.Time
		if start != nil {
			interval.Start = &start.Time
		}
		if end != nil {
			interval.End = &end.Time
		}
		result = append(result, interval)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate context intervals: %w", err)
	}
	return result, nil
}

// ConfirmReviewDisconnects exposes the starts of sustained disconnections.
func (s *Rooms) ConfirmReviewDisconnects(ctx context.Context, now time.Time) error {
	rows, err := s.db.QueryContext(ctx, `
SELECT room_id,id FROM review_intervals WHERE start_seq IS NULL AND observed_at<=$1 LIMIT 64`,
		s.timestamp(now.Add(-connectionGap)))
	if err != nil {
		return fmt.Errorf("read due context connection changes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type candidate struct{ room, id string }
	var due []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.room, &item.id); err != nil {
			return fmt.Errorf("scan due connection change: %w", err)
		}
		due = append(due, item)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate due context connection changes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close due context connection changes: %w", err)
	}
	for _, item := range due {
		if err := s.confirmReviewDisconnect(ctx, item.room, item.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Rooms) confirmReviewDisconnect(ctx context.Context, roomID, id string) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockExamGroup(ctx, tx, roomID); err != nil {
		return err
	}
	if err := s.lockRoom(ctx, tx, roomID); errors.Is(err, ErrRoomNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	alias, changed, err := s.reconcileAllowedRoom(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if changed {
		return s.reconciledError(tx, alias, changed, nil)
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM review_intervals WHERE room_id=$1 AND id=$2 AND start_seq IS NULL)`,
		roomID, id).Scan(&pending); err != nil {
		return fmt.Errorf("check due context interval: %w", err)
	}
	if !pending {
		return nil
	}
	seq, err := nextReviewSeq(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE review_intervals SET start_seq=$1 WHERE room_id=$2 AND id=$3", seq, roomID, id); err != nil {
		return fmt.Errorf("confirm context disconnection: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit context disconnection: %w", err)
	}
	return nil
}

// closeReviewIntervals ends tracking at End Room. This boundary does not imply
// that focus or connectivity recovered. Pending gaps shorter than the grace are discarded.
func (s *Rooms) closeReviewIntervals(ctx context.Context, tx *sql.Tx, roomID string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM review_intervals WHERE room_id=$1 AND start_seq IS NULL AND observed_at>$2`,
		roomID, s.timestamp(now.Add(-connectionGap))); err != nil {
		return fmt.Errorf("discard pending gaps at room closure: %w", err)
	}
	var open bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM review_intervals WHERE room_id=$1 AND end_seq IS NULL)`, roomID).Scan(&open); err != nil {
		return fmt.Errorf("check context at room closure: %w", err)
	}
	if !open {
		return nil
	}
	seq, err := nextReviewSeq(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE review_intervals SET start_seq=COALESCE(start_seq,$1),end_seq=$1,ended_at=$2 WHERE room_id=$3 AND end_seq IS NULL`,
		seq, s.timestamp(now), roomID); err != nil {
		return fmt.Errorf("freeze context at room closure: %w", err)
	}
	return nil
}
