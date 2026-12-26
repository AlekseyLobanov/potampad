package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

// TaskPreview contains only the initial task and its execution configuration.
// Preview reads never acquire a seat or a session.
type TaskPreview struct {
	Document         Document          `json:"document"`
	Runtime          *RuntimeReference `json:"runtime"`
	Prelude          string            `json:"prelude"`
	Postlude         string            `json:"postlude"`
	Policy           map[string]any    `json:"policy"`
	Files            []RoomFileInfo    `json:"files"`
	ExecutionEnabled bool              `json:"execution_enabled"`
}

type TaskBlocks struct {
	Prelude  string `json:"prelude"`
	Postlude string `json:"postlude"`
}

func (s *Rooms) previewAuthority(ctx context.Context, tx *sql.Tx, alias, token, grant string) (string, error) {
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT r.id FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE r.alias=$1 AND EXISTS (SELECT 1 FROM management_audit a WHERE a.room_id=r.id AND a.action='room.created')", alias).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrRoomNotFound
		}
		return "", fmt.Errorf("read preview room: %w", err)
	}
	if grant != "" {
		if err := checkGrant(ctx, tx, id, access.Hash(grant)); err != nil {
			return "", err
		}
	} else {
		account, err := s.sessionAccount(ctx, tx, alias, access.Hash(token))
		if err != nil {
			return "", err
		}
		if account.Session.Role != access.Reviewer {
			return "", access.ErrReviewerRequired
		}
	}
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return "", err
	}
	if e.state(now) == ManagedClosed {
		return "", access.ErrRoomClosed
	}
	return id, nil
}

func (s *Rooms) TaskPreview(ctx context.Context, alias, token, grant string) (TaskPreview, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return TaskPreview{}, err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := s.previewAuthority(ctx, tx, alias, token, grant)
	if err != nil {
		return TaskPreview{}, err
	}
	cut, err := s.globalExportCut(ctx, tx, id)
	if err != nil {
		return TaskPreview{}, err
	}
	doc, err := reviewRevision(ctx, tx, cut, 0, nil)
	if err != nil {
		return TaskPreview{}, err
	}
	state := cut.state
	state.Document = doc
	state.Execution.Enabled, err = executionEnabled(ctx, tx, id)
	if err != nil {
		return TaskPreview{}, err
	}
	runtime, err := s.selectedRuntime(ctx, tx, state, true)
	if err != nil && !errors.Is(err, ErrRuntimeUnavailable) {
		return TaskPreview{}, err
	}
	_, prelude, postlude, err := readPinned(ctx, tx, id)
	if err != nil {
		return TaskPreview{}, err
	}
	files, err := effectiveFiles(ctx, tx, id)
	if err != nil {
		return TaskPreview{}, err
	}
	manifest := make([]RoomFileInfo, 0, len(files))
	for _, f := range files {
		manifest = append(manifest, f.RoomFileInfo)
	}
	return TaskPreview{Document: doc, Runtime: runtime, Prelude: prelude, Postlude: postlude, Policy: settings.ProjectPolicy(state.Policy, false), Files: manifest, ExecutionEnabled: runtime != nil && state.Execution.Enabled}, nil
}

func (s *Rooms) TaskPreviewFile(ctx context.Context, alias, token, grant, name, version, digest string) (RoomFileInfo, []byte, error) {
	if !ValidFileName(name) || version == "" || digest == "" {
		return RoomFileInfo{}, nil, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := s.previewAuthority(ctx, tx, alias, token, grant)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	files, err := effectiveFiles(ctx, tx, id)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	for _, f := range files {
		if f.Name == name {
			if f.Version != version || f.SHA256 != digest {
				return RoomFileInfo{}, nil, ErrClassroomVersion
			}
			body, err := readFileBody(ctx, tx, f)
			return f.RoomFileInfo, body, err
		}
	}
	return RoomFileInfo{}, nil, ErrFileNotFound
}

func (s *Rooms) ReviewerTaskBlocks(ctx context.Context, alias, token string) (TaskBlocks, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return TaskBlocks{}, err
	}
	defer func() { _ = tx.Rollback() }()
	account, err := s.account(ctx, tx, alias, access.Hash(token))
	if err != nil {
		return TaskBlocks{}, err
	}
	if account.Session.Role != access.Reviewer {
		return TaskBlocks{}, access.ErrReviewerRequired
	}
	_, prelude, postlude, err := readPinned(ctx, tx, account.Room.ID)
	return TaskBlocks{Prelude: prelude, Postlude: postlude}, err
}
