package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"example.com/potampad/backend/internal/access"
)

// ExpireRuns reconciles saved deadlines, including after process restart.
func (s *Rooms) ExpireRuns(ctx context.Context, now time.Time) (int, error) {
	const pageSize = 128
	rows, err := s.db.QueryContext(ctx, `
SELECT room_id FROM execution_runs WHERE finish_seq IS NULL AND deadline<=$1 ORDER BY deadline LIMIT $2`, s.timestamp(now), pageSize)
	if err != nil {
		return 0, fmt.Errorf("list expired runs: %w", err)
	}
	ids := make([]string, 0, pageSize)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("read expired run room: %w", err)
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("read expired run rooms: %w", err)
	}
	var count int
	for _, id := range ids {
		expired, err := s.expireRun(ctx, id, now)
		if err != nil {
			return count, err
		}
		if expired {
			count++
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
	if _, err := s.finishRun(ctx, tx, &state, RunFinished{RunID: record.RunID, Status: RunInterrupted}, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit expired run: %w", err)
	}
	return true, nil
}

type ExecutionState struct {
	Enabled   bool        `json:"enabled"`
	ActiveRun *RunStarted `json:"active_run"`
}

func executionState(ctx context.Context, tx *sql.Tx, id string) (ExecutionState, error) {
	enabled, err := executionEnabled(ctx, tx, id)
	if err != nil || !enabled {
		return ExecutionState{}, err
	}
	run, err := readRun(ctx, tx, id, "")
	switch {
	case err == nil:
		return ExecutionState{Enabled: true, ActiveRun: &run.RunStarted}, nil
	case errors.Is(err, ErrRunNotFound):
		return ExecutionState{Enabled: true}, nil
	default:
		return ExecutionState{}, err
	}
}
