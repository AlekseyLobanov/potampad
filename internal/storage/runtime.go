package storage

import (
	"context"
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
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
)

const pythonLanguage = "python"

var ErrLanguageLocked = errors.New("room language is locked to Python")

type (
	RuntimeReference = webui.RuntimeReference
	pinnedRuntime    struct {
		Manifest string           `json:"manifest"`
		Runtime  RuntimeReference `json:"runtime"`
	}
	ExecutionPreparation struct {
		Runtime  RuntimeReference `json:"runtime"`
		Prelude  string           `json:"prelude"`
		Postlude string           `json:"postlude"`
	}
	PreloadPolicy struct {
		Mode      string `json:"preload_mode"`
		TimeoutMS int64  `json:"preload_timeout_ms"`
		Retries   int    `json:"preload_retries"`
	}
	PublicPreload struct {
		RuntimeReference
		Policy PreloadPolicy `json:"preload_policy"`
	}
)

func (s *Rooms) assignRuntime(in *ManagedRoomInput, policy *settings.Policy) (string, error) {
	if in.Runtime == "" && in.Prelude == "" && in.Postlude == "" {
		return "", nil
	}
	if in.Language != "" && in.Language != pythonLanguage {
		return "", ErrLanguageLocked
	}
	if strings.ContainsRune(in.Prelude, 0) || strings.ContainsRune(in.Postlude, 0) || !utf8.ValidString(in.Prelude) || !utf8.ValidString(in.Postlude) || len(in.Prelude) > 64<<10 || len(in.Postlude) > 64<<10 {
		return "", collaboration.ErrInvalidRequest
	}
	if policy.CodeExecution == nil || !slices.Contains(policy.AllowedLanguages, pythonLanguage) || !slices.Contains(policy.CodeExecution.AllowedLanguages, pythonLanguage) {
		return "", ErrRuntimeUnavailable
	}
	key := in.Runtime
	if key == "" {
		key = "python-base"
	}
	reference, raw, ok := s.runtimes.Current(key)
	if !ok || reference.Language != pythonLanguage {
		return "", ErrRuntimeUnavailable
	}
	in.Language = pythonLanguage
	policy.DefaultLanguage = pythonLanguage
	policy.AllowedLanguages = []string{pythonLanguage}
	execution := *policy.CodeExecution
	execution.AllowedLanguages = []string{pythonLanguage}
	execution.EnabledByDefault = true
	if key == "python-ml" && execution.RuntimeLoadTimeout < execution.PreloadTimeout {
		execution.RuntimeLoadTimeout = execution.PreloadTimeout
	}
	policy.CodeExecution = &execution
	data, _ := json.Marshal(pinnedRuntime{Manifest: string(raw), Runtime: reference})
	return string(data), nil
}

func readPinned(ctx context.Context, db queryer, id string) (*RuntimeReference, string, string, error) {
	var raw []byte
	var prelude, postlude string
	err := db.QueryRowContext(ctx, "SELECT profile_manifest,prelude,postlude FROM room_extensions WHERE room_id=$1", id).Scan(&raw, &prelude, &postlude)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("read pinned runtime: %w", err)
	}
	if len(raw) == 0 {
		return nil, prelude, postlude, nil
	}
	var pinned pinnedRuntime
	if json.Unmarshal(raw, &pinned) != nil {
		return nil, "", "", ErrRuntimeUnavailable
	}
	derived, err := webui.ParseRuntimeReference([]byte(pinned.Manifest))
	if err != nil || !sameRuntime(derived, pinned.Runtime) {
		return nil, "", "", ErrRuntimeUnavailable
	}
	return &derived, prelude, postlude, nil
}

func sameRuntime(a, b RuntimeReference) bool {
	if (a.ProfileID == nil) != (b.ProfileID == nil) {
		return false
	}
	if a.ProfileID != nil && *a.ProfileID != *b.ProfileID {
		return false
	}
	a.ProfileID = nil
	b.ProfileID = nil
	return a == b
}

func (s *Rooms) selectedRuntime(ctx context.Context, db queryer, state RoomAccess, available bool) (*RuntimeReference, error) {
	policy := state.Policy.CodeExecution
	if policy == nil || !state.Execution.Enabled || !slices.Contains(policy.AllowedLanguages, state.Document.Language) {
		return nil, nil
	}
	pinned, _, _, err := readPinned(ctx, db, state.Room.ID)
	if err != nil {
		return nil, err
	}
	if pinned != nil {
		if pinned.Language != state.Document.Language {
			return nil, ErrRuntimeUnavailable
		}
		if available {
			found, _, ok := s.runtimes.Lookup(pinned.ManifestDigest, true)
			if !ok || !sameRuntime(found, *pinned) {
				return nil, ErrRuntimeUnavailable
			}
		}
		return pinned, nil
	}
	key := state.Document.Language
	if key == pythonLanguage {
		key = "python-base"
	}
	reference, _, ok := s.runtimes.Current(key)
	if !available {
		reference, _, ok = s.runtimes.Configured(key)
	}
	if !ok {
		if available {
			return nil, ErrRuntimeUnavailable
		}
		return nil, nil
	}
	return &reference, nil
}

func (s *Rooms) ExecutionPreparation(ctx context.Context, actor collaboration.Actor) (ExecutionPreparation, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.account(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	if state.Session.Role == access.Delegated {
		return ExecutionPreparation{}, access.ErrClientForbidden
	}
	e, err := readExam(ctx, tx, state.Room.ID)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	if e.state(s.now().UTC().Truncate(time.Microsecond)) == ManagedClosed {
		return ExecutionPreparation{}, access.ErrRoomClosed
	}
	if !state.Session.Rights.CanEdit {
		return ExecutionPreparation{}, access.ErrClientForbidden
	}
	state.Execution.Enabled, err = executionEnabled(ctx, tx, state.Room.ID)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	reference, err := s.selectedRuntime(ctx, tx, state, true)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	if reference == nil {
		return ExecutionPreparation{}, ErrExecutionForbidden
	}
	_, prelude, postlude, err := readPinned(ctx, tx, state.Room.ID)
	if err != nil {
		return ExecutionPreparation{}, err
	}
	return ExecutionPreparation{Runtime: *reference, Prelude: prelude, Postlude: postlude}, nil
}

func (s *Rooms) publicPreload(ctx context.Context, tx *sql.Tx, id string) (*PublicPreload, error) {
	var raw []byte
	var language string
	if err := tx.QueryRowContext(ctx, "SELECT s.policy_json,d.language FROM room_settings s JOIN document_heads d ON d.room_id=s.room_id WHERE s.room_id=$1", id).Scan(&raw, &language); err != nil {
		return nil, fmt.Errorf("read preload configuration: %w", err)
	}
	var policy settings.Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return nil, fmt.Errorf("decode preload policy: %w", err)
	}
	if policy.CodeExecution == nil || policy.CodeExecution.PreloadMode != "before_join" {
		return nil, nil
	}
	enabled, err := executionEnabled(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	state := RoomAccess{Room: Room{ID: id}, Policy: policy, Document: Document{Language: language}, Execution: ExecutionState{Enabled: enabled}}
	reference, err := s.selectedRuntime(ctx, tx, state, false)
	if err != nil {
		return nil, err
	}
	if reference == nil {
		return nil, nil
	}
	projected := policy.CodeExecution
	return &PublicPreload{RuntimeReference: *reference, Policy: PreloadPolicy{Mode: projected.PreloadMode, TimeoutMS: projected.PreloadTimeout.Milliseconds(), Retries: projected.PreloadRetries}}, nil
}

func (s *Rooms) runManifest(ctx context.Context, tx *sql.Tx, state RoomAccess, floor clientFloor, req StartRunRequest) (string, error) {
	strict := req.ManifestDigest != "" || floor.protocol >= collaboration.ClassroomProtocol
	reference, err := s.selectedRuntime(ctx, tx, state, strict)
	if strict {
		if err != nil {
			return "", err
		}
		if reference == nil || req.ManifestDigest != reference.ManifestDigest {
			return "", ErrRuntimeUnavailable
		}
	}
	if reference == nil {
		return "", nil
	}
	return reference.ManifestDigest, nil
}

func (s *Rooms) bootstrapRuntime(ctx context.Context, tx *sql.Tx, state *RoomAccess, version int) error {
	if version < collaboration.ExecutionProtocol || state.Policy.CodeExecution == nil {
		return nil
	}
	reference, err := s.selectedRuntime(ctx, tx, *state, false)
	if err != nil {
		return err
	}
	state.Execution.Runtime = reference
	return nil
}
