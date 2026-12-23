package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

// ExpireRuns reconciles saved deadlines, including after process restart.
func (s *Rooms) ExpireRuns(ctx context.Context, now time.Time, notify ...func(string)) (int, error) {
	const pageSize = 128
	rows, err := s.db.QueryContext(ctx, `
SELECT run.room_id,rooms.alias FROM execution_runs run JOIN rooms ON rooms.id=run.room_id
WHERE run.finish_seq IS NULL AND run.deadline<=$1 ORDER BY run.deadline LIMIT $2`, s.timestamp(now), pageSize)
	if err != nil {
		return 0, fmt.Errorf("list expired runs: %w", err)
	}
	type candidate struct{ id, alias string }
	ids := make([]candidate, 0, pageSize)
	for rows.Next() {
		var room candidate
		if err := rows.Scan(&room.id, &room.alias); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("read expired run room: %w", err)
		}
		ids = append(ids, room)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("read expired run rooms: %w", err)
	}
	var count int
	for _, room := range ids {
		expired, err := s.expireRun(ctx, room.id, now)
		if err != nil {
			return count, err
		}
		if expired {
			count++
			if len(notify) != 0 {
				notify[0](room.alias)
			}
		}
	}
	return count, nil
}

func (s *Rooms) expireRun(ctx context.Context, id string, now time.Time) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return false, err
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return false, nil
		}
		return false, err
	}
	record, err := readRun(ctx, tx, id, "")
	if errors.Is(err, ErrRunNotFound) {
		return false, nil
	}
	if err != nil || now.Before(record.Deadline) {
		return false, err
	}
	state := RoomAccess{Room: Room{ID: id}}
	err = tx.QueryRowContext(ctx, `
SELECT r.status,h.event_seq FROM rooms r JOIN document_heads h ON r.id=h.room_id WHERE r.id=$1`,
		id).Scan(&state.Room.Status, &state.Document.EventSeq)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && state.Room.Status != access.OpenStatus) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read room for run reconciliation: %w", err)
	}
	decisionNow := s.now().UTC().Truncate(time.Microsecond)
	if err := s.checkMaintenanceGroup(ctx, tx, id, decisionNow); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return false, nil
		}
		return false, err
	}
	full, err := s.closureState(ctx, tx, state.Room)
	if err != nil {
		return false, err
	}
	if err := s.commitExpiredLocked(ctx, tx, full, nil, decisionNow); err != nil {
		if errors.Is(err, access.ErrRoomClosed) {
			return true, nil
		}
		return false, err
	}
	if _, err := s.finishRun(ctx, tx, &state, RunFinished{RunID: record.RunID, Status: RunInterrupted}, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit expired run: %w", err)
	}
	return true, nil
}

type ExecutionState struct {
	Runtime    *RuntimeReference `json:"runtime,omitempty"`
	Enabled    bool              `json:"enabled"`
	ShowActive bool              `json:"show_active"`
	ActiveRun  *RunStarted       `json:"active_run"`
}

func executionState(ctx context.Context, tx *sql.Tx, id string) (ExecutionState, error) {
	enabled, err := executionEnabled(ctx, tx, id)
	if err != nil || !enabled {
		return ExecutionState{}, err
	}
	run, err := readRun(ctx, tx, id, "")
	switch {
	case err == nil:
		var changed bool
		err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM room_events WHERE room_id=$1 AND seq>$2 AND event_type='document.language_changed'),
       COALESCE(payload->>'author_display_name','')
FROM room_events WHERE room_id=$1 AND seq=$2`,
			id, run.startSeq).Scan(&changed, &run.AuthorDisplayName)
		if err != nil {
			return ExecutionState{}, fmt.Errorf("read active run language boundary: %w", err)
		}
		if run.AuthorDisplayName == "" {
			point := authorPoint{event: run.startSeq}
			names, err := readAuthorNames(ctx, tx, id, []authorPoint{point})
			if err != nil {
				return ExecutionState{}, err
			}
			run.AuthorDisplayName = names[point]
		}
		return ExecutionState{Enabled: true, ActiveRun: &run.RunStarted, ShowActive: !changed}, nil
	case errors.Is(err, ErrRunNotFound):
		return ExecutionState{Enabled: true}, nil
	default:
		return ExecutionState{}, err
	}
}
