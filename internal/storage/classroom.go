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
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

var (
	ErrIdempotencyConflict = errors.New("idempotency key reused with different request")
	ErrClassroomVersion    = errors.New("classroom metadata version conflict")
	ErrGroupNotFound       = errors.New("room group not found")
	ErrRuntimeUnavailable  = errors.New("runtime assignment unavailable")
)

const (
	ManagedWaiting              = "waiting"
	ManagedScheduled            = "scheduled"
	ManagedRunning              = "running"
	ManagedClosed               = "closed"
	maxTitleRunes               = 200
	defaultManagedAliasAttempts = 10
	minAliasWordWithSeparator   = 4
	maxNotesBytes               = 16 << 10
	maxTimeLimitMS              = int64(365 * 24 * time.Hour / time.Millisecond)
)

// ManagedRoomInput is the public room creation contract. Policy resolution is
// supplied by the service and is never part of a request or replay receipt.
type ManagedRoomInput struct {
	GroupID       *string                                           `json:"group_id"`
	Title         string                                            `json:"title"`
	Notes         string                                            `json:"notes"`
	BeginAt       *time.Time                                        `json:"begin_at"`
	EndAt         *time.Time                                        `json:"end_at"`
	TimeLimitMS   *int64                                            `json:"time_limit_ms"`
	MaxUsers      *int                                              `json:"max_users"`
	Language      string                                            `json:"language"`
	Content       string                                            `json:"content"`
	Runtime       string                                            `json:"runtime"`
	Prelude       string                                            `json:"prelude"`
	Postlude      string                                            `json:"postlude"`
	AliasRules    *alias.Rules                                      `json:"-"`
	AliasAttempts int                                               `json:"-"`
	Policy        settings.Policy                                   `json:"-"`
	ResolvePolicy func(settings.Overrides) (settings.Policy, error) `json:"-"`
}

type RoomMetadata struct {
	Title   string `json:"title"`
	Notes   string `json:"notes"`
	Version int64  `json:"version"`
}

type MetadataPatch struct {
	ExpectedVersion int64   `json:"expected_version"`
	Title           *string `json:"title"`
	Notes           *string `json:"notes"`
}

type ManagedRoom struct {
	RoomMetadata
	ID              string         `json:"id"`
	Alias           string         `json:"alias"`
	RoomURL         string         `json:"room_url"`
	GroupID         *string        `json:"group_id"`
	Status          string         `json:"status"`
	CreatedAt       time.Time      `json:"created_at"`
	BeginAt         *time.Time     `json:"begin_at"`
	EndAt           *time.Time     `json:"end_at"`
	TimeLimitMS     *int64         `json:"time_limit_ms"`
	MaxUsers        *int           `json:"max_users"`
	EffectivePolicy map[string]any `json:"effective_policy"`
	Summary         ManagedSummary `json:"summary"`
}

type ManagedSummary struct {
	FirstJoinAt      *time.Time `json:"first_join_at"`
	LastEditAt       *time.Time `json:"last_edit_at"`
	DeadlineAt       *time.Time `json:"deadline_at"`
	ClosedAt         *time.Time `json:"closed_at"`
	CloseReason      *string    `json:"close_reason"`
	ParticipantCount int64      `json:"participant_count"`
	ActiveSeats      int64      `json:"active_seats"`
	Revision         int64      `json:"revision"`
	RunCount         int64      `json:"run_count"`
	SizeBytes        int64      `json:"size_bytes"`
}

func validMetadata(title, notes string) bool {
	return utf8.ValidString(title) && utf8.ValidString(notes) && utf8.RuneCountInString(title) <= maxTitleRunes && len(notes) <= maxNotesBytes && !strings.ContainsRune(title, 0) && !strings.ContainsRune(notes, 0)
}

func validateManaged(in ManagedRoomInput, policy settings.Policy) error {
	if !validMetadata(in.Title, in.Notes) || (in.GroupID != nil && !validID(*in.GroupID)) || !utf8.ValidString(in.Content) || strings.ContainsAny(in.Content, "\x00\r") || len(in.Content) > policy.MaxDocumentBytes {
		return collaboration.ErrInvalidRequest
	}
	if (in.BeginAt == nil) != (in.EndAt == nil) || (in.BeginAt != nil && !in.BeginAt.Before(*in.EndAt)) {
		return collaboration.ErrInvalidRequest
	}
	if in.TimeLimitMS != nil && (*in.TimeLimitMS <= 0 || *in.TimeLimitMS > maxTimeLimitMS) {
		return collaboration.ErrInvalidRequest
	}
	if in.MaxUsers != nil && (*in.MaxUsers < 1 || *in.MaxUsers > policy.MaxParticipants) {
		return collaboration.ErrInvalidRequest
	}
	if !slices.Contains(policy.AllowedLanguages, in.Language) {
		return collaboration.ErrInvalidRequest
	}
	return nil
}

func (s *Rooms) CreateManagedRoom(ctx context.Context, actor Principal, key string, in ManagedRoomInput) (ManagedRoom, error) {
	if in.GroupID != nil {
		in.GroupID = new(strings.ToLower(*in.GroupID))
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return ManagedRoom{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return ManagedRoom{}, err
	}
	var replay ManagedRoom
	receipt, found, err := s.claimManagementRequest(ctx, tx, actor, "POST", "/api/v1/manage/rooms", key, in, &replay, now)
	if err != nil {
		return ManagedRoom{}, err
	}
	if found {
		return s.replayManagedRoom(ctx, tx, actor, replay)
	}

	policy, err := s.managedPolicy(ctx, tx, in)
	if err != nil {
		return ManagedRoom{}, err
	}
	pinned, err := s.assignRuntime(&in, &policy)
	if err != nil {
		return ManagedRoom{}, err
	}
	if in.Language == "" {
		in.Language = policy.DefaultLanguage
	}
	in.BeginAt, in.EndAt = canonicalClassroomTime(in.BeginAt), canonicalClassroomTime(in.EndAt)
	if err := validateManaged(in, policy); err != nil {
		return ManagedRoom{}, err
	}
	roomAlias, err := s.reserveManagedAlias(ctx, tx, actor, in)
	if err != nil {
		return ManagedRoom{}, err
	}
	id := newUUID(now)
	metadata := RoomMetadata{Title: in.Title, Notes: in.Notes, Version: 1}
	room := ManagedRoom{RoomMetadata: metadata, ID: id, Alias: roomAlias, GroupID: in.GroupID, Status: ManagedWaiting, CreatedAt: now, BeginAt: in.BeginAt, EndAt: in.EndAt, TimeLimitMS: in.TimeLimitMS, MaxUsers: in.MaxUsers, EffectivePolicy: settings.ProjectPolicy(policy, true)}
	room.RoomURL = "/r/" + room.Alias
	room.Summary.DeadlineAt = in.EndAt
	room.Summary.SizeBytes = int64(len(in.Content))
	if in.BeginAt != nil && now.Before(*in.BeginAt) {
		room.Status = ManagedScheduled
	}
	if err := s.persistManagedRoom(ctx, tx, room, in, policy); err != nil {
		return ManagedRoom{}, err
	}
	if pinned != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE room_extensions SET profile_manifest=$2,prelude=$3,postlude=$4 WHERE room_id=$1", room.ID, pinned, in.Prelude, in.Postlude); err != nil {
			return ManagedRoom{}, fmt.Errorf("persist assigned runtime: %w", err)
		}
	}
	if err := s.managementAudit(ctx, tx, actor, "room.created", room.ID, "", now); err != nil {
		return ManagedRoom{}, err
	}
	if err := s.finishManagementRequest(ctx, tx, receipt, room, "", room.ID, now); err != nil {
		return ManagedRoom{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManagedRoom{}, fmt.Errorf("commit managed room: %w", err)
	}
	return room, nil
}

func (s *Rooms) managedPolicy(ctx context.Context, tx *sql.Tx, in ManagedRoomInput) (settings.Policy, error) {
	policy := in.Policy
	if in.ResolvePolicy != nil {
		overrides, err := s.loadOverrides(ctx, tx, true)
		if err != nil {
			return settings.Policy{}, err
		}
		resolved, err := in.ResolvePolicy(overrides)
		if err != nil {
			return settings.Policy{}, fmt.Errorf("resolve managed room policy: %w", err)
		}
		policy = resolved
	}
	resolved, err := settings.Resolve(policy, nil)
	if err != nil {
		return settings.Policy{}, fmt.Errorf("validate managed room policy: %w", err)
	}
	if resolved.CodeExecution != nil {
		execution := resolved.CodeExecution.ForLanguages(resolved.AllowedLanguages)
		resolved.CodeExecution = &execution
	}
	return resolved, nil
}

func (s *Rooms) persistManagedRoom(ctx context.Context, tx *sql.Tx, room ManagedRoom, in ManagedRoomInput, policy settings.Policy) error {
	// Deliberately discard the random verifier secret: only an explicit reviewer
	// link issuance can grant access to this room.
	digest := access.Hash(access.ReviewerSecret(policy.ReviewerSecretLength))
	if _, err := tx.ExecContext(ctx, "INSERT INTO rooms(id,alias,status,reviewer_secret_hash,created_at,last_activity_at) VALUES($1,$2,'open',$3,$4,$4)", room.ID, room.Alias, digest[:], s.timestamp(room.CreatedAt)); err != nil {
		return fmt.Errorf("insert managed room: %w", err)
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("encode managed policy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO room_settings(room_id,schema_version,policy_id,policy_json,created_at) VALUES($1,$2,$3,$4,$5)", room.ID, policy.SchemaVersion, policy.PolicyID, string(raw), s.timestamp(room.CreatedAt)); err != nil {
		return fmt.Errorf("insert managed policy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO room_extensions(room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users) VALUES($1,$2,$3,$4,$5,$6,$7,$6,$8)`, room.ID, in.GroupID, in.Title, in.Notes, s.optionalTimestamp(in.BeginAt), s.optionalTimestamp(in.EndAt), in.TimeLimitMS, in.MaxUsers); err != nil {
		return fmt.Errorf("insert managed extension: %w", err)
	}
	if err := s.initializeRoomDocument(ctx, tx, Room{ID: room.ID, CreatedAt: room.CreatedAt}, in.Language, in.Content); err != nil {
		return err
	}
	if policy.CodeExecution != nil {
		if _, err := tx.ExecContext(ctx, "INSERT INTO room_execution(room_id,enabled,requires_v2) VALUES($1,$2,$2)", room.ID, policy.CodeExecution.EnabledByDefault); err != nil {
			return fmt.Errorf("insert managed execution: %w", err)
		}
	}
	return nil
}

func (s *Rooms) optionalTimestamp(value *time.Time) any {
	if value == nil {
		return nil
	}
	return s.timestamp(*value)
}

func canonicalClassroomTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	return new(value.UTC().Truncate(time.Microsecond))
}

// reserveManagedAlias runs after acquiring the group write lock. Existing
// rooms and previous creation receipts retain their original aliases.
func (s *Rooms) reserveManagedAlias(ctx context.Context, tx *sql.Tx, actor Principal, in ManagedRoomInput) (string, error) {
	rules := alias.DefaultRules()
	if in.AliasRules != nil {
		rules = *in.AliasRules
	}
	generator, err := alias.NewGenerator(rules)
	if err != nil {
		return "", fmt.Errorf("generate managed alias: %w", err)
	}
	prefix := generator.GenerateWord()
	if in.GroupID != nil {
		if err := s.lockManagedCreationGroup(ctx, tx, actor, *in.GroupID); err != nil {
			return "", err
		}
		var saved sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT alias_prefix FROM room_groups WHERE id=$1", *in.GroupID).Scan(&saved); err != nil {
			return "", fmt.Errorf("read group alias prefix: %w", err)
		}
		if saved.Valid {
			prefix = saved.String
		} else {
			if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET alias_prefix=$2 WHERE id=$1", *in.GroupID, prefix); err != nil {
				return "", fmt.Errorf("assign group alias prefix: %w", err)
			}
		}
	}
	if len(prefix)+rules.WordCount*minAliasWordWithSeparator > rules.MaxLength {
		return "", alias.ErrInvalidAlias
	}
	attempts := in.AliasAttempts
	if attempts == 0 {
		attempts = defaultManagedAliasAttempts
	}
	for range attempts {
		candidate := prefix + "-" + generator.Generate()
		if _, err := generator.Normalize(candidate); err != nil {
			continue
		}
		err := reserveAlias(ctx, tx, candidate)
		if errors.Is(err, ErrAliasTaken) {
			continue
		}
		if err != nil {
			return "", err
		}
		return candidate, nil
	}
	return "", ErrAliasTaken
}
