package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

var (
	ErrNoteNotFound = errors.New("review note not found")
	ErrNoteConflict = errors.New("review note version changed")
)

const maxNoteBytes = 4096

func (s *Rooms) CreateReviewNote(ctx context.Context, actor collaboration.Actor, in history.NoteCreate) (history.ReviewNote, error) {
	return s.writeReviewNote(ctx, actor, in.Text, func(tx *sql.Tx, cut historyCut) (history.ReviewNote, error) {
		if cut.state.Room.Status != access.OpenStatus {
			return history.ReviewNote{}, access.ErrRoomClosed
		}
		return newReviewNote(ctx, tx, cut, in)
	})
}

func (s *Rooms) UpdateReviewNote(ctx context.Context, actor collaboration.Actor, id string, in history.NoteUpdate) (history.ReviewNote, error) {
	if !validID(id) || in.ExpectedVersion < 1 {
		return history.ReviewNote{}, collaboration.ErrInvalidRequest
	}
	return s.writeReviewNote(ctx, actor, in.Text, func(tx *sql.Tx, cut historyCut) (history.ReviewNote, error) {
		var raw []byte
		err := tx.QueryRowContext(ctx, `
SELECT payload FROM review_note_versions WHERE room_id=$1 AND note_id=$2 ORDER BY version DESC LIMIT 1`,
			cut.state.Room.ID, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return history.ReviewNote{}, ErrNoteNotFound
		}
		if err != nil {
			return history.ReviewNote{}, fmt.Errorf("read prior note version: %w", err)
		}
		note, err := decodeReviewNote(raw)
		if err != nil {
			return note, err
		}
		if note.Version != in.ExpectedVersion {
			return history.ReviewNote{}, ErrNoteConflict
		}
		note.Before = note.Text
		note.Version++
		return note, nil
	})
}

func newReviewNote(ctx context.Context, tx *sql.Tx, cut historyCut, in history.NoteCreate) (history.ReviewNote, error) {
	session := cut.state.Session
	note := history.ReviewNote{
		ID: newUUID(time.Now()), Version: 1, Author: session.ParticipantID, AuthorName: session.DisplayName,
	}
	if in.Live {
		if in.Event != nil || in.Revision != 0 {
			return history.ReviewNote{}, collaboration.ErrInvalidRequest
		}
		note.Revision, note.Event = cut.revision, cut.event
		return note, nil
	}
	doc, err := reviewRevision(ctx, tx, cut, in.Revision, nil)
	if err != nil {
		return history.ReviewNote{}, err
	}
	if in.Event != nil && *in.Event != doc.EventSeq {
		doc, err = reviewRevision(ctx, tx, cut, in.Revision, in.Event)
		if err != nil {
			return history.ReviewNote{}, err
		}
	}
	var anchor timestampValue
	if err := tx.QueryRowContext(ctx, "SELECT recorded_at FROM room_events WHERE room_id=$1 AND seq=$2",
		cut.state.Room.ID, doc.EventSeq).Scan(&anchor); err != nil {
		return history.ReviewNote{}, fmt.Errorf("read review note anchor: %w", err)
	}
	note.Revision, note.Event, note.AnchorAt = doc.Revision, doc.EventSeq, anchor.Time
	return note, nil
}

func (s *Rooms) writeReviewNote(ctx context.Context, actor collaboration.Actor, text string,
	edit func(*sql.Tx, historyCut) (history.ReviewNote, error),
) (history.ReviewNote, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > maxNoteBytes || strings.ContainsRune(text, 0) || !utf8.ValidString(text) {
		return history.ReviewNote{}, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return history.ReviewNote{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.roomForWrite(ctx, tx, actor.Alias); err != nil {
		return history.ReviewNote{}, err
	}
	cut, err := s.reviewCut(ctx, tx, actor, nil)
	if err != nil {
		return history.ReviewNote{}, err
	}
	session := cut.state.Session
	if session.Role != access.Reviewer {
		return history.ReviewNote{}, access.ErrReviewerRequired
	}
	changed, err := s.reconcileAllowedLocked(ctx, tx, cut.state)
	if err != nil {
		return history.ReviewNote{}, err
	}
	if changed {
		cut, err = s.reviewCut(ctx, tx, actor, nil)
		if err != nil {
			return history.ReviewNote{}, err
		}
	}
	note, err := edit(tx, cut)
	if err != nil {
		return history.ReviewNote{}, s.reconciledError(tx, actor.Alias, changed, err)
	}
	roomID := cut.state.Room.ID
	note.Seq, err = nextReviewSeq(ctx, tx, roomID)
	if err != nil {
		return history.ReviewNote{}, err
	}
	note.Editor, note.EditorName, note.Text = session.ParticipantID, session.DisplayName, text
	note.RecordedAt = time.Now().UTC().Truncate(time.Microsecond)
	if note.AnchorAt.IsZero() {
		note.AnchorAt = note.RecordedAt
	}
	raw, err := json.Marshal(note)
	if err != nil {
		return history.ReviewNote{}, fmt.Errorf("encode review note: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO review_note_versions(room_id,note_id,version,review_seq,anchor_event_seq,payload)
VALUES($1,$2,$3,$4,$5,$6)`, roomID, note.ID, note.Version, note.Seq, note.Event, string(raw)); err != nil {
		return history.ReviewNote{}, fmt.Errorf("write review note version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return history.ReviewNote{}, fmt.Errorf("commit review note version: %w", err)
	}
	s.notifyIf(actor.Alias, changed)
	return note, nil
}

func readReviewNotes(ctx context.Context, tx *sql.Tx, cut historyCut) ([]history.ReviewNote, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT payload FROM review_note_versions WHERE room_id=$1 AND review_seq<=$2 AND anchor_event_seq<=$3 ORDER BY review_seq`,
		cut.state.Room.ID, cut.review, cut.event)
	if err != nil {
		return nil, fmt.Errorf("read review note history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []history.ReviewNote{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("read review note version: %w", err)
		}
		note, err := decodeReviewNote(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, note)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review note history: %w", err)
	}
	return result, nil
}

func decodeReviewNote(raw []byte) (history.ReviewNote, error) {
	var note history.ReviewNote
	if err := json.Unmarshal(raw, &note); err != nil {
		return note, fmt.Errorf("decode review note version: %w", err)
	}
	return note, nil
}

func latestReviewNotes(journal []history.ReviewNote) []history.ReviewNote {
	index := make(map[string]int)
	result := []history.ReviewNote{}
	for _, note := range journal {
		i, found := index[note.ID]
		if !found {
			i = len(result)
			index[note.ID] = i
			result = append(result, note)
		} else {
			result[i] = note
		}
	}
	return result
}
