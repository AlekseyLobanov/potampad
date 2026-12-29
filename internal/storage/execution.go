package storage

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const (
	RunCompleted   = "completed"
	RunError       = "error"
	RunTimedOut    = "timed_out"
	RunOutputLimit = "output_limit"
	RunStopped     = "stopped"
	RunInterrupted = "interrupted"

	executionStarted  = "execution.started"
	executionFinished = "execution.finished"
	executionChanged  = "execution.changed"
	deliveryAllowance = 2 * time.Second
)

var (
	ErrExecutionForbidden = errors.New("code execution is unavailable")
	ErrExecutionOutput    = errors.New("execution output too large")
	ErrRunNotFound        = errors.New("run not found")
)

type ExecutionRateError struct{ RetryAfter time.Duration }

func (e ExecutionRateError) Error() string { return "run interval has not elapsed" }

type Command struct {
	RequestID string `json:"request_id"`
	ClientID  string `json:"client_id"`
}

type SetExecutionRequest struct {
	Command
	Enabled bool `json:"enabled"`
}

type SetExecutionReply struct {
	Enabled  bool  `json:"enabled"`
	EventSeq int64 `json:"event_seq"`
}

type StartRunRequest struct {
	ManifestDigest string `json:"manifest_digest,omitempty"`
	Command
	Revision int64  `json:"revision"`
	Language string `json:"language"`
	EventSeq int64  `json:"event_seq"`
}

type StartRunReply struct {
	ManifestDigest string    `json:"manifest_digest,omitempty"`
	RunID          string    `json:"run_id"`
	Revision       int64     `json:"revision"`
	Language       string    `json:"language"`
	Deadline       time.Time `json:"deadline"`
	FinishToken    string    `json:"finish_token"`
}

type FinishRunRequest struct {
	Command
	FinishToken string `json:"finish_token"`
	Status      string `json:"status"`
	Stdout      string `json:"stdout"`
	Stderr      string `json:"stderr"`
	DurationMS  int64  `json:"duration_ms"`
}

type StopRunRequest struct {
	Command
	FinishToken string `json:"finish_token,omitempty"`
}

type RunTerminalReply struct {
	RunID    string `json:"run_id"`
	Status   string `json:"status"`
	EventSeq int64  `json:"event_seq"`
}

type RunStarted struct {
	ManifestDigest    string    `json:"manifest_digest,omitempty"`
	RunID             string    `json:"run_id"`
	ParticipantID     string    `json:"participant_id"`
	ClientID          string    `json:"client_id"`
	Revision          int64     `json:"revision"`
	Language          string    `json:"language"`
	Deadline          time.Time `json:"deadline"`
	AuthorDisplayName string    `json:"author_display_name,omitempty"`
}

type RunFinished struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS *int64 `json:"duration_ms"`
}

type runRecord struct {
	RunStarted
	startSeq  int64
	sessionID string
	digest    []byte
	finishSeq sql.NullInt64
	status    sql.NullString
}

func executionCommand[T any](ctx context.Context, s *Rooms, actor collaboration.Actor, cmd Command, kind, runID string,
	payload any, apply func(*sql.Tx, RoomAccess, clientFloor) (T, error),
) (T, error) {
	var zero T
	if !validID(cmd.RequestID) || (runID != "" && !validID(runID)) {
		return zero, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.roomForWrite(ctx, tx, actor.Alias); err != nil {
		return zero, err
	}
	state, err := s.sessionAccount(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return zero, err
	}
	if err := s.lockedAccountAccess(ctx, tx, state); err != nil {
		return zero, err
	}
	floor, err := readClientFloor(ctx, tx, state, cmd.ClientID)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal([]any{kind, runID, payload})
	if err != nil {
		return zero, fmt.Errorf("encode execution command: %w", err)
	}
	digest := sha256.Sum256(encoded)
	prior, found, err := readExecutionReceipt[T](ctx, tx, state, cmd, digest)
	if err != nil || found {
		return prior, err
	}
	reply, err := apply(tx, state, floor)
	if err != nil {
		return zero, err
	}
	raw, err := json.Marshal(reply)
	if err != nil {
		return zero, fmt.Errorf("encode execution receipt: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO execution_commands(room_id,client_id,request_id,session_id,fingerprint,reply) VALUES($1,$2,$3,$4,$5,$6)`,
		state.Room.ID, cmd.ClientID, cmd.RequestID, state.Session.ID, digest[:], string(raw)); err != nil {
		return zero, fmt.Errorf("record execution command: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return zero, fmt.Errorf("commit execution command: %w", err)
	}
	return reply, nil
}

func readExecutionReceipt[T any](ctx context.Context, tx *sql.Tx, state RoomAccess, cmd Command, digest [sha256.Size]byte) (T, bool, error) {
	var reply T
	var fingerprint, raw []byte
	var sessionID string
	err := tx.QueryRowContext(ctx, `
SELECT session_id,fingerprint,reply FROM execution_commands WHERE room_id=$1 AND client_id=$2 AND request_id=$3`,
		state.Room.ID, cmd.ClientID, cmd.RequestID).Scan(&sessionID, &fingerprint, &raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return reply, false, nil
	case err != nil:
		return reply, false, fmt.Errorf("read execution receipt: %w", err)
	case sessionID != state.Session.ID:
		return reply, false, access.ErrClientForbidden
	case subtle.ConstantTimeCompare(digest[:], fingerprint) != 1:
		return reply, false, collaboration.ErrIdempotencyConflict
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return reply, false, fmt.Errorf("decode execution receipt: %w", err)
	}
	return reply, true, nil
}

func (s *Rooms) SetExecution(ctx context.Context, actor collaboration.Actor, req SetExecutionRequest) (SetExecutionReply, error) {
	return executionCommand(ctx, s, actor, req.Command, executionChanged, "", req, func(tx *sql.Tx, state RoomAccess, _ clientFloor) (SetExecutionReply, error) {
		return s.setExecution(ctx, tx, state, req.Enabled)
	})
}

func (s *Rooms) setExecution(ctx context.Context, tx *sql.Tx, state RoomAccess, enabled bool) (SetExecutionReply, error) {
	switch {
	case state.Session.Role != access.Reviewer:
		return SetExecutionReply{}, access.ErrReviewerRequired
	case state.Room.Status != access.OpenStatus:
		return SetExecutionReply{}, access.ErrRoomClosed
	case state.Policy.CodeExecution == nil || !state.Policy.CodeExecution.ReviewerCanToggle ||
		len(state.Policy.CodeExecution.AllowedLanguages) == 0:
		return SetExecutionReply{}, ErrExecutionForbidden
	}
	return s.changeExecutionEnabled(ctx, tx, state, enabled, time.Now().UTC().Truncate(time.Microsecond))
}

func (s *Rooms) changeExecutionEnabled(ctx context.Context, tx *sql.Tx, state RoomAccess, enabled bool, now time.Time) (SetExecutionReply, error) {
	current, err := executionEnabled(ctx, tx, state.Room.ID)
	if err != nil {
		return SetExecutionReply{}, err
	}
	reply := SetExecutionReply{Enabled: enabled, EventSeq: state.Document.EventSeq}
	if current == enabled {
		return reply, nil
	}
	if !enabled {
		if err := s.interruptRun(ctx, tx, &state, now); err != nil {
			return SetExecutionReply{}, err
		}
	}
	reply.EventSeq, err = s.appendExecution(ctx, tx, &state, executionChanged, map[string]bool{"enabled": enabled}, now)
	if err != nil {
		return SetExecutionReply{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE room_execution SET enabled=$2,requires_v2=requires_v2 OR $2 WHERE room_id=$1", state.Room.ID, enabled); err != nil {
		return SetExecutionReply{}, fmt.Errorf("store room execution status: %w", err)
	}
	return reply, s.touchRoom(ctx, tx, state.Room.ID)
}

func (s *Rooms) StartRun(ctx context.Context, actor collaboration.Actor, req StartRunRequest) (StartRunReply, error) {
	return executionCommand(ctx, s, actor, req.Command, executionStarted, "", req, func(tx *sql.Tx, state RoomAccess, floor clientFloor) (StartRunReply, error) {
		return s.startRun(ctx, tx, state, floor, req)
	})
}

func (s *Rooms) startRun(ctx context.Context, tx *sql.Tx, state RoomAccess, floor clientFloor, req StartRunRequest) (StartRunReply, error) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	policy := state.Policy.CodeExecution
	switch {
	case state.Room.Status != access.OpenStatus:
		return StartRunReply{}, access.ErrRoomClosed
	case !state.Session.Rights.CanEdit:
		return StartRunReply{}, access.ErrClientForbidden
	case policy == nil || !slices.Contains(policy.AllowedLanguages, req.Language):
		return StartRunReply{}, ErrExecutionForbidden
	}
	enabled, err := executionEnabled(ctx, tx, state.Room.ID)
	if err != nil || !enabled {
		if err == nil {
			err = ErrExecutionForbidden
		}
		return StartRunReply{}, err
	}
	if err := checkRunVersion(ctx, tx, state, floor, req); err != nil {
		return StartRunReply{}, err
	}
	state.Execution.Enabled = enabled
	manifestDigest, err := s.runManifest(ctx, tx, state, floor, req)
	if err != nil {
		return StartRunReply{}, err
	}
	if err := s.checkRunSlot(ctx, tx, &state, now); err != nil {
		return StartRunReply{}, err
	}
	if err := s.sealGroup(ctx, tx, state.Room.ID, "execution_started"); err != nil {
		return StartRunReply{}, err
	}
	started := RunStarted{
		ManifestDigest: manifestDigest,
		RunID:          newUUID(now), ParticipantID: state.Session.ParticipantID, ClientID: req.ClientID,
		AuthorDisplayName: state.Session.DisplayName,
		Revision:          req.Revision, Language: req.Language, Deadline: now.Add(policy.ExecutionTimeout).Add(deliveryAllowance),
	}
	seq, err := s.appendExecution(ctx, tx, &state, executionStarted, started, now)
	if err != nil {
		return StartRunReply{}, err
	}
	secret := access.SessionToken()
	digest := access.Hash(secret)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO execution_runs (room_id,id,participant_id,client_id,session_id,revision,language,started_at,deadline,start_seq,finish_digest)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		state.Room.ID, started.RunID, started.ParticipantID, req.ClientID, state.Session.ID, started.Revision, started.Language,
		s.timestamp(now), s.timestamp(started.Deadline), seq, digest[:]); err != nil {
		return StartRunReply{}, fmt.Errorf("store execution start: %w", err)
	}
	replyDigest := ""
	if req.ManifestDigest != "" || floor.protocol >= collaboration.ClassroomProtocol {
		replyDigest = manifestDigest
	}
	return StartRunReply{
		ManifestDigest: replyDigest,
		RunID:          started.RunID, Revision: started.Revision, Language: started.Language,
		Deadline: started.Deadline, FinishToken: secret,
	}, s.touchRoom(ctx, tx, state.Room.ID)
}

func checkRunVersion(ctx context.Context, tx *sql.Tx, state RoomAccess, floor clientFloor, req StartRunRequest) error {
	if req.EventSeq < floor.event || req.EventSeq > state.Document.EventSeq ||
		req.Revision != state.Document.Revision || req.Language != state.Document.Language {
		return collaboration.ErrStateConflict
	}
	var changed bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM room_events WHERE room_id=$1 AND seq>$2 AND event_type='document.language_changed')`,
		state.Room.ID, req.EventSeq).Scan(&changed)
	if err != nil {
		return fmt.Errorf("check run language boundary: %w", err)
	}
	if changed {
		return collaboration.ErrStateConflict
	}
	return nil
}

func (s *Rooms) checkRunSlot(ctx context.Context, tx *sql.Tx, state *RoomAccess, now time.Time) error {
	record, err := readRun(ctx, tx, state.Room.ID, "")
	if err == nil {
		if now.Before(record.Deadline) {
			return collaboration.ErrStateConflict
		}
		if _, err := s.finishRun(ctx, tx, state, RunFinished{RunID: record.RunID, Status: RunInterrupted}, now); err != nil {
			return err
		}
	} else if !errors.Is(err, ErrRunNotFound) {
		return err
	}
	var last timestampValue
	err = tx.QueryRowContext(ctx, "SELECT started_at FROM execution_runs WHERE room_id=$1 ORDER BY start_seq DESC LIMIT 1", state.Room.ID).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read previous execution time: %w", err)
	}
	if err == nil {
		if wait := last.Add(state.Policy.CodeExecution.MinRunInterval).Sub(now); wait > 0 {
			return ExecutionRateError{RetryAfter: wait}
		}
	}
	return nil
}

func (s *Rooms) FinishRun(ctx context.Context, actor collaboration.Actor, id string, req FinishRunRequest) (RunTerminalReply, error) {
	if !validID(id) {
		return RunTerminalReply{}, ErrRunNotFound
	}
	return executionCommand(ctx, s, actor, req.Command, "finish", id, req, func(tx *sql.Tx, state RoomAccess, _ clientFloor) (RunTerminalReply, error) {
		record, err := readRun(ctx, tx, state.Room.ID, id)
		if err != nil {
			return RunTerminalReply{}, err
		}
		hash := access.Hash(req.FinishToken)
		if record.clientMismatch(state, req.ClientID) || subtle.ConstantTimeCompare(hash[:], record.digest) != 1 {
			return RunTerminalReply{}, access.ErrClientForbidden
		}
		if record.finishSeq.Valid {
			return record.terminal(), nil
		}
		result, err := makeRunResult(state, id, req)
		if err != nil {
			return RunTerminalReply{}, err
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.Before(record.Deadline) {
			result = RunFinished{RunID: id, Status: RunInterrupted}
		}
		return s.finishRun(ctx, tx, &state, result, now)
	})
}

func makeRunResult(state RoomAccess, id string, req FinishRunRequest) (RunFinished, error) {
	if !slices.Contains([]string{RunCompleted, RunError, RunTimedOut, RunOutputLimit}, req.Status) ||
		(req.DurationMS < 0 || req.DurationMS > collaboration.MaxSequence) || !utf8.ValidString(req.Stdout) || !utf8.ValidString(req.Stderr) {
		return RunFinished{}, collaboration.ErrInvalidRequest
	}
	limit := state.Policy.CodeExecution.MaxOutputBytes
	if len(req.Stdout) > limit || len(req.Stderr) > limit-len(req.Stdout) {
		return RunFinished{}, ErrExecutionOutput
	}
	// PostgreSQL JSONB cannot represent NUL. Keep the same plain-text
	// projection on both stores and enforce the original input byte limit.
	return RunFinished{
		RunID: id, Status: req.Status, DurationMS: &req.DurationMS,
		Stdout: strings.ReplaceAll(req.Stdout, "\x00", ""),
		Stderr: strings.ReplaceAll(req.Stderr, "\x00", ""),
	}, nil
}

func (s *Rooms) StopRun(ctx context.Context, actor collaboration.Actor, id string, req StopRunRequest) (RunTerminalReply, error) {
	if !validID(id) {
		return RunTerminalReply{}, ErrRunNotFound
	}
	return executionCommand(ctx, s, actor, req.Command, "stop", id, req, func(tx *sql.Tx, state RoomAccess, _ clientFloor) (RunTerminalReply, error) {
		record, err := readRun(ctx, tx, state.Room.ID, id)
		if err != nil {
			return RunTerminalReply{}, err
		}
		if state.Session.Role != access.Reviewer {
			hash := access.Hash(req.FinishToken)
			if record.clientMismatch(state, req.ClientID) || subtle.ConstantTimeCompare(hash[:], record.digest) != 1 {
				return RunTerminalReply{}, access.ErrClientForbidden
			}
		}
		if record.finishSeq.Valid {
			return record.terminal(), nil
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		status := RunStopped
		if !now.Before(record.Deadline) {
			status = RunInterrupted
		}
		return s.finishRun(ctx, tx, &state, RunFinished{RunID: id, Status: status}, now)
	})
}

func (run runRecord) clientMismatch(state RoomAccess, clientID string) bool {
	return run.ClientID != clientID || run.sessionID != state.Session.ID
}

func (run runRecord) terminal() RunTerminalReply {
	return RunTerminalReply{RunID: run.RunID, Status: run.status.String, EventSeq: run.finishSeq.Int64}
}

func (s *Rooms) interruptRun(ctx context.Context, tx *sql.Tx, state *RoomAccess, now time.Time) error {
	if state.Policy.CodeExecution == nil {
		return nil
	}
	record, err := readRun(ctx, tx, state.Room.ID, "")
	if errors.Is(err, ErrRunNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.finishRun(ctx, tx, state, RunFinished{RunID: record.RunID, Status: RunInterrupted}, now)
	return err
}

func (s *Rooms) finishRun(ctx context.Context, tx *sql.Tx, state *RoomAccess, result RunFinished, now time.Time) (RunTerminalReply, error) {
	seq, err := s.appendExecution(ctx, tx, state, executionFinished, result, now)
	if err != nil {
		return RunTerminalReply{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE execution_runs SET finish_seq=$3,status=$4 WHERE room_id=$1 AND id=$2",
		state.Room.ID, result.RunID, seq, result.Status); err != nil {
		return RunTerminalReply{}, fmt.Errorf("store execution outcome: %w", err)
	}
	return RunTerminalReply{RunID: result.RunID, Status: result.Status, EventSeq: seq}, nil
}

func (s *Rooms) appendExecution(ctx context.Context, tx *sql.Tx, state *RoomAccess, kind string, payload any, now time.Time) (int64, error) {
	if state.Document.EventSeq == collaboration.MaxSequence {
		return 0, collaboration.ErrInvalidRequest
	}
	seq := state.Document.EventSeq + 1
	if err := s.appendEvent(ctx, tx, *state, seq, kind, payload, now); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE document_heads SET event_seq=$2 WHERE room_id=$1", state.Room.ID, seq); err != nil {
		return 0, fmt.Errorf("advance execution event: %w", err)
	}
	state.Document.EventSeq = seq
	return seq, nil
}

func executionEnabled(ctx context.Context, tx *sql.Tx, roomID string) (bool, error) {
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM room_execution WHERE room_id=$1", roomID).Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("read room execution status: %w", err)
	}
	return enabled, nil
}

func readRun(ctx context.Context, tx *sql.Tx, roomID, runID string) (runRecord, error) {
	const selectRun = `SELECT id,participant_id,client_id,revision,language,deadline,session_id,finish_digest,finish_seq,status,start_seq
FROM execution_runs WHERE room_id=$1`
	var row *sql.Row
	if runID == "" {
		row = tx.QueryRowContext(ctx, selectRun+" AND finish_seq IS NULL", roomID)
	} else {
		row = tx.QueryRowContext(ctx, selectRun+" AND id=$2", roomID, runID)
	}
	var record runRecord
	var deadline timestampValue
	if err := row.Scan(&record.RunID, &record.ParticipantID, &record.ClientID, &record.Revision, &record.Language,
		&deadline, &record.sessionID, &record.digest, &record.finishSeq, &record.status, &record.startSeq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return runRecord{}, ErrRunNotFound
		}
		return runRecord{}, fmt.Errorf("read execution record: %w", err)
	}
	record.Deadline = deadline.Time
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(payload->>'manifest_digest','') FROM room_events WHERE room_id=$1 AND seq=$2", roomID, record.startSeq).Scan(&record.ManifestDigest); err != nil {
		return runRecord{}, fmt.Errorf("read execution runtime identity: %w", err)
	}
	return record, nil
}

func verifyProtocol(ctx context.Context, tx *sql.Tx, roomID string, version int) error {
	e, err := readExam(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if version < collaboration.LegacyProtocol || version > collaboration.ClassroomProtocol || (e.classroom && version != collaboration.ClassroomProtocol) {
		return collaboration.ErrUpgradeRequired
	}
	if version >= collaboration.ExecutionProtocol {
		return nil
	}
	var required bool
	err = tx.QueryRowContext(ctx, "SELECT requires_v2 FROM room_execution WHERE room_id=$1", roomID).Scan(&required)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read room protocol requirement: %w", err)
	}
	if required {
		return collaboration.ErrUpgradeRequired
	}
	return nil
}
