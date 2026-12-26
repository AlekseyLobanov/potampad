package room

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

var (
	ErrPublicCreationDisabled = errors.New("public creation disabled")
	ErrRateLimited            = protection.ErrRateLimited
	ErrInvalidName            = errors.New("invalid display name")
)

const maxNameLength = 40

const bearerSession = "bearer"

type repository interface {
	TaskPreview(context.Context, string, string, string) (storage.TaskPreview, error)
	TaskPreviewFile(context.Context, string, string, string, string, string, string) (storage.RoomFileInfo, []byte, error)
	ReviewerTaskBlocks(context.Context, string, string) (storage.TaskBlocks, error)
	RoomFiles(context.Context, collaboration.Actor) ([]storage.RoomFileInfo, error)
	RoomFile(context.Context, collaboration.Actor, string) (storage.RoomFileInfo, []byte, error)
	ExecutionPreparation(context.Context, collaboration.Actor) (storage.ExecutionPreparation, error)
	Availability(context.Context, string) (storage.Availability, error)
	ExamState(context.Context, collaboration.Actor) (storage.ExamState, error)
	ListAdmissions(context.Context, storage.Principal, string, storage.ClassroomPage) ([]storage.Admission, error)
	RevokeAdmission(context.Context, storage.Principal, string, string) error
	ReviewerMetadata(context.Context, collaboration.Actor) (storage.RoomMetadata, error)
	PatchReviewerMetadata(context.Context, collaboration.Actor, storage.MetadataPatch) (storage.RoomMetadata, error)
	SetExecution(context.Context, collaboration.Actor, storage.SetExecutionRequest) (storage.SetExecutionReply, error)
	StartRun(context.Context, collaboration.Actor, storage.StartRunRequest) (storage.StartRunReply, error)
	FinishRun(context.Context, collaboration.Actor, string, storage.FinishRunRequest) (storage.RunTerminalReply, error)
	StopRun(context.Context, collaboration.Actor, string, storage.StopRunRequest) (storage.RunTerminalReply, error)
	collaboration.Repository
	Create(context.Context, storage.CreateInput) (storage.Room, error)
	AliasReserved(context.Context, string) (bool, error)
	Overrides(context.Context) (settings.Overrides, error)
	Account(context.Context, string, access.Digest) (storage.RoomAccess, error)
	Join(context.Context, storage.JoinInput) (storage.Joined, error)
	Logout(context.Context, string, access.Digest) error
	SetAdmission(context.Context, collaboration.Actor, bool) error
	RecordContext(context.Context, collaboration.Actor, history.ContextSignal) error
	ObserveRoomConnection(context.Context, string, string, bool, time.Time) error
	IssueReviewerGrant(context.Context, string, access.Digest, access.Digest) error
	BootstrapVersion(context.Context, string, access.Digest, int) (storage.RoomAccess, string, error)
	CheckClient(context.Context, string, string, access.Digest) (string, error)
	ReadExport(context.Context, collaboration.Actor) (export.Cut, error)
	ReviewHistory(context.Context, collaboration.Actor, history.Query) (any, error)
	CreateReviewNote(context.Context, collaboration.Actor, history.NoteCreate) (history.ReviewNote, error)
	UpdateReviewNote(context.Context, collaboration.Actor, string, history.NoteUpdate) (history.ReviewNote, error)
	CloseRoom(context.Context, collaboration.Actor) (storage.CloseResult, bool, error)
	MarkHistoryBoundary(context.Context, collaboration.Actor, storage.HistoryBoundary) error
	DisconnectHistory(context.Context, collaboration.Actor, string, int64) error
}

type Config struct {
	Runtime         *runtimeconfig.Provider
	Alias           config.Alias
	ResolveSettings func(settings.Overrides) (config.EditableSettings, error)
}

type Service struct {
	repo       repository
	edits      *collaboration.Service
	cfg        Config
	generator  *alias.Generator
	logger     *zap.Logger
	streamDone chan struct{}
	streamStop sync.Once
	rate       *protection.Limiter
}

func NewService(cfg Config, logger *zap.Logger, repo repository) (*Service, error) {
	generator, err := alias.NewGenerator(alias.Rules{
		WordlistID: cfg.Alias.WordlistID, WordCount: cfg.Alias.WordCount,
		MinLength: cfg.Alias.MinLength, MaxLength: cfg.Alias.MaxLength,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize room aliases: %w", err)
	}
	limiter := protection.NewLimiter(func() config.Protection {
		if cfg.Runtime != nil {
			return cfg.Runtime.Protection()
		}
		return config.DefaultProtection()
	})
	return &Service{rate: limiter, cfg: cfg, logger: logger.Named("room"), repo: repo, edits: collaboration.NewService(repo), generator: generator, streamDone: make(chan struct{})}, nil
}

func (s *Service) Edits() *collaboration.Service { return s.edits }

func (s *Service) StreamsDone() <-chan struct{} { return s.streamDone }

func (s *Service) StopStreams() {
	s.streamStop.Do(func() { close(s.streamDone) })
}

type Metadata struct {
	ID              string    `json:"id"`
	Alias           string    `json:"alias"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	AdmissionLocked bool      `json:"admission_locked"`
}

type SessionResult struct {
	Room    Metadata       `json:"room"`
	Session access.Session `json:"session"`
}

type Created struct {
	SessionResult
	ReviewerLink
	RoomURL string `json:"room_url"`
}

type ReviewerLink struct {
	Secret string `json:"reviewer_secret"`
	URL    string `json:"reviewer_url"`
}

type CreateRequest struct {
	Alias       string `json:"alias"`
	Language    string `json:"language"`
	DisplayName string `json:"display_name"`
	SessionMode string `json:"session_mode"`
}

type JoinRequest struct {
	ProtocolVersion int    `json:"protocol_version,omitempty"`
	DisplayName     string `json:"display_name"`
	SessionMode     string `json:"session_mode"`
	Secret          string `json:"secret,omitempty"`
}

type Bootstrap struct {
	ExamState       *storage.ExamState     `json:"exam_state,omitempty"`
	ReportContext   bool                   `json:"report_context,omitempty"`
	Execution       storage.ExecutionState `json:"execution"`
	ClientID        string                 `json:"client_id"`
	InitialRevision int64                  `json:"initial_revision"`
	InitialEventSeq int64                  `json:"initial_event_seq"`
	Room            Metadata               `json:"room"`
	Document        storage.Document       `json:"document"`
	Settings        map[string]any         `json:"settings"`
	Rights          access.Rights          `json:"rights"`
}

func (s *Service) Runtime() *runtimeconfig.Provider { return s.cfg.Runtime }

func (s *Service) PublicCreation(ctx context.Context) (bool, error) {
	if s.cfg.Runtime != nil {
		return s.cfg.Runtime.Current().Settings.Creation.PublicCreationEnabled, nil
	}
	overrides, err := s.repo.Overrides(ctx)
	if err != nil {
		return false, fmt.Errorf("room creation defaults: %w", err)
	}
	policy, err := s.cfg.ResolveSettings(overrides)
	if err != nil {
		return false, fmt.Errorf("effective room defaults: %w", err)
	}
	return policy.Creation.PublicCreationEnabled, nil
}

// SuggestAlias returns an available candidate. Creation still claims the alias
// atomically, so a concurrent creation can take the candidate before submission.
func (s *Service) SuggestAlias(ctx context.Context) (string, error) {
	for range s.cfg.Alias.GenerationAttempts {
		candidate := s.generator.Generate()
		reserved, err := s.repo.AliasReserved(ctx, candidate)
		if err != nil {
			return "", fmt.Errorf("check suggested alias: %w", err)
		}
		if !reserved {
			return candidate, nil
		}
	}
	return "", nil
}

func (s *Service) Create(ctx context.Context, req CreateRequest, address string) (Created, string, error) {
	return s.create(ctx, req, address, s.publicPolicy)
}

func (s *Service) CreateAsAdmin(ctx context.Context, req CreateRequest, address string) (Created, string, error) {
	return s.create(ctx, req, address, func(overrides settings.Overrides) (settings.Policy, error) {
		policy, err := s.cfg.ResolveSettings(overrides)
		if err != nil {
			return settings.Policy{}, fmt.Errorf("resolve administrator room defaults: %w", err)
		}
		return policy.RoomDefaults, nil
	})
}

func (s *Service) create(ctx context.Context, req CreateRequest, address string, resolve func(settings.Overrides) (settings.Policy, error)) (Created, string, error) {
	if decision := s.rate.Allow("create", address, time.Now()); !decision.Allowed {
		return Created{}, "", fmt.Errorf("room creation admission: %w", decision.Err())
	}
	name, err := displayName(req.DisplayName)
	if err != nil {
		return Created{}, "", err
	}
	if name == "" {
		return Created{}, "", access.ErrDisplayNameRequired
	}
	token := access.SessionToken()
	input := storage.CreateInput{
		Language: req.Language, DisplayName: name,
		SessionDigest: access.Hash(token), ResolvePolicy: resolve,
	}
	stored, err := s.createAlias(ctx, input, req.Alias)
	if err != nil {
		return Created{}, "", err
	}
	s.logger.Debug("issued room creator session", zap.String("room_id", stored.ID))
	result := Created{
		Room: Info(stored), Session: access.Session{
			ID: stored.SessionID, ParticipantID: stored.ReviewerID, DisplayName: name, Role: access.Reviewer,
			ExpiresAt: stored.SessionExpiresAt, Rights: access.Reviewer.Rights(true),
		},
		RoomURL:      roomURL(stored.Alias),
		ReviewerLink: reviewerLink(stored.Alias, stored.ReviewerSecret),
	}
	if req.SessionMode == bearerSession {
		result.Session.Token = token
	}
	return result, token, nil
}

func (s *Service) publicPolicy(overrides settings.Overrides) (settings.Policy, error) {
	resolved, err := s.cfg.ResolveSettings(overrides)
	if err != nil {
		return settings.Policy{}, fmt.Errorf("resolve defaults for creation: %w", err)
	}
	if !resolved.Creation.PublicCreationEnabled {
		return settings.Policy{}, ErrPublicCreationDisabled
	}
	return resolved.RoomDefaults, nil
}

func (s *Service) createAlias(ctx context.Context, in storage.CreateInput, requested string) (storage.Room, error) {
	if strings.TrimSpace(requested) != "" {
		if !s.cfg.Alias.AllowCustom {
			return storage.Room{}, fmt.Errorf("custom aliases are disabled: %w", alias.ErrInvalidAlias)
		}
		normalized, err := s.generator.Normalize(requested)
		if err != nil {
			return storage.Room{}, fmt.Errorf("normalize requested alias: %w", err)
		}
		in.Alias = normalized
		stored, err := s.repo.Create(ctx, in)
		if err != nil {
			return storage.Room{}, fmt.Errorf("create room with requested alias: %w", err)
		}
		return stored, nil
	}
	for range s.cfg.Alias.GenerationAttempts {
		in.Alias = s.generator.Generate()
		stored, err := s.repo.Create(ctx, in)
		if err == nil {
			return stored, nil
		}
		if !errors.Is(err, storage.ErrAliasTaken) {
			return storage.Room{}, fmt.Errorf("create room with generated alias: %w", err)
		}
	}
	return storage.Room{}, storage.ErrAliasTaken
}

func (s *Service) Enter(ctx context.Context, roomAlias, previous, address string, req JoinRequest, reviewer bool) (SessionResult, string, error) {
	scope := "join"
	if reviewer {
		scope = "reviewer"
	}
	if decision := s.rate.Allow(scope, address, time.Now()); !decision.Allowed {
		return SessionResult{}, "", fmt.Errorf("room entry admission: %w", decision.Err())
	}
	name, err := displayName(req.DisplayName)
	if err != nil {
		return SessionResult{}, "", err
	}
	normalized, err := s.generator.Normalize(roomAlias)
	if err != nil {
		return SessionResult{}, "", fmt.Errorf("normalize room entry alias: %w", err)
	}
	token := access.SessionToken()
	in := storage.JoinInput{Alias: normalized, DisplayName: name, Token: access.Hash(token), ProtocolVersion: req.ProtocolVersion}
	if previous != "" {
		digest := access.Hash(previous)
		in.Previous = &digest
	}
	if reviewer {
		if !access.ValidReviewerSecret(req.Secret) {
			return SessionResult{}, "", access.ErrInvalidReviewer
		}
		digest := access.Hash(req.Secret)
		in.Reviewer = &digest
	}
	joined, err := s.repo.Join(ctx, in)
	if err != nil {
		return SessionResult{}, "", fmt.Errorf("open room session: %w", err)
	}
	result := SessionResult{Room: Info(joined.Room), Session: joined.Session}
	if req.SessionMode == bearerSession {
		result.Session.Token = token
		if !joined.Issued {
			result.Session.Token = previous
		}
	}
	if joined.Renewed && req.SessionMode != bearerSession {
		token = previous
	} else if !joined.Issued {
		token = ""
	}
	return result, token, nil
}

func (s *Service) CreateReviewNote(ctx context.Context, actor collaboration.Actor, in history.NoteCreate) (history.ReviewNote, error) {
	note, err := s.repo.CreateReviewNote(ctx, actor, in)
	if err != nil {
		return history.ReviewNote{}, fmt.Errorf("create review note: %w", err)
	}
	return note, nil
}

func (s *Service) UpdateReviewNote(ctx context.Context, actor collaboration.Actor, id string, in history.NoteUpdate) (history.ReviewNote, error) {
	note, err := s.repo.UpdateReviewNote(ctx, actor, id, in)
	if err != nil {
		return history.ReviewNote{}, fmt.Errorf("edit review note: %w", err)
	}
	return note, nil
}

func (s *Service) SetAdmission(ctx context.Context, actor collaboration.Actor, locked bool) error {
	if err := s.repo.SetAdmission(ctx, actor, locked); err != nil {
		return fmt.Errorf("update room admission: %w", err)
	}
	return nil
}

func (s *Service) RecordContext(ctx context.Context, actor collaboration.Actor, signal history.ContextSignal) error {
	if signal.ClientID == "" || signal.Sequence < 1 || signal.Sequence > collaboration.MaxSequence {
		return collaboration.ErrInvalidRequest
	}
	if _, err := s.repo.CheckClient(ctx, actor.Alias, signal.ClientID, actor.Token); err != nil {
		return fmt.Errorf("verify context client ownership: %w", err)
	}
	if decision := s.rate.Allow("telemetry", "context:"+signal.ClientID, time.Now()); !decision.Allowed {
		return fmt.Errorf("context report admission: %w", decision.Err())
	}
	if err := s.repo.RecordContext(ctx, actor, signal); err != nil {
		return fmt.Errorf("record browser context: %w", err)
	}
	return nil
}

func (s *Service) ObserveRoomConnection(ctx context.Context, alias, client string, connected bool, now time.Time) error {
	if err := s.repo.ObserveRoomConnection(ctx, alias, client, connected, now); err != nil {
		return fmt.Errorf("record room connection: %w", err)
	}
	return nil
}

func (s *Service) Account(ctx context.Context, roomAlias, credential string) (storage.RoomAccess, error) {
	if credential == "" {
		return storage.RoomAccess{}, access.ErrSessionRequired
	}
	account, err := s.repo.Account(ctx, roomAlias, access.Hash(credential))
	if err != nil {
		return storage.RoomAccess{}, fmt.Errorf("load current room session: %w", err)
	}
	return account, nil
}

func (s *Service) Logout(ctx context.Context, roomAlias, credential string) error {
	if credential == "" {
		return access.ErrSessionRequired
	}
	if err := s.repo.Logout(ctx, roomAlias, access.Hash(credential)); err != nil {
		return fmt.Errorf("log out room session: %w", err)
	}
	return nil
}

func (s *Service) IssueReviewerLink(ctx context.Context, roomAlias, credential string) (ReviewerLink, error) {
	account, err := s.Account(ctx, roomAlias, credential)
	if err != nil {
		return ReviewerLink{}, err
	}
	if !account.Session.Rights.CanIssueReviewerLink {
		return ReviewerLink{}, access.ErrReviewerRequired
	}
	if decision := s.rate.Allow("reviewer_link", account.Session.ID, time.Now()); !decision.Allowed {
		return ReviewerLink{}, fmt.Errorf("reviewer link admission: %w", decision.Err())
	}
	length := account.Policy.ReviewerSecretLength
	if length == 0 {
		length = access.MinReviewerLength
	}
	secret := access.ReviewerSecret(length)
	if err := s.repo.IssueReviewerGrant(ctx, roomAlias, access.Hash(credential), access.Hash(secret)); err != nil {
		return ReviewerLink{}, fmt.Errorf("issue room reviewer link: %w", err)
	}
	return reviewerLink(roomAlias, secret), nil
}

func (s *Service) Bootstrap(ctx context.Context, roomAlias, credential string) (Bootstrap, error) {
	return s.BootstrapVersion(ctx, roomAlias, credential, collaboration.LegacyProtocol)
}

func (s *Service) BootstrapVersion(ctx context.Context, roomAlias, credential string, version int) (Bootstrap, error) {
	if credential == "" {
		return Bootstrap{}, access.ErrSessionRequired
	}
	account, id, err := s.repo.BootstrapVersion(ctx, roomAlias, access.Hash(credential), version)
	if err != nil {
		return Bootstrap{}, fmt.Errorf("bootstrap editor: %w", err)
	}
	policy := settings.ProjectPolicy(account.Policy, account.Session.Rights.CanReview)
	policy["protocol_version"] = version
	return Bootstrap{
		ExamState:     account.Exam,
		ReportContext: account.Policy.ContextTrackingEnabled && account.Session.Role == access.Participant && account.Room.Status == access.OpenStatus,
		ClientID:      id, InitialRevision: account.Document.Revision, InitialEventSeq: account.Document.EventSeq,
		Room: Info(account.Room), Document: account.Document, Rights: account.Session.Rights, Execution: account.Execution,
		Settings: policy,
	}, nil
}

// CheckClient returns the verified client's room ID.
func (s *Service) CheckClient(ctx context.Context, roomAlias, clientID, credential string) (string, error) {
	if credential == "" {
		return "", access.ErrSessionRequired
	}
	roomID, err := s.repo.CheckClient(ctx, roomAlias, clientID, access.Hash(credential))
	if err != nil {
		return "", fmt.Errorf("check editor client: %w", err)
	}
	return roomID, nil
}

// AllowSyncMetrics limits reports from a previously verified editor client.
func (s *Service) AllowSyncMetrics(clientID string) protection.Decision {
	return s.rate.Allow("telemetry", "metrics:"+clientID, time.Now())
}

func (s *Service) Limiter() *protection.Limiter { return s.rate }

func (s *Service) ReadExport(ctx context.Context, actor collaboration.Actor) (export.Cut, error) {
	cut, err := s.repo.ReadExport(ctx, actor)
	if err != nil {
		return export.Cut{}, fmt.Errorf("read portable history: %w", err)
	}
	return cut, nil
}

func (s *Service) ReviewHistory(ctx context.Context, actor collaboration.Actor, q history.Query) (any, error) {
	data, err := s.repo.ReviewHistory(ctx, actor, q)
	if err != nil {
		return nil, fmt.Errorf("read reviewer history: %w", err)
	}
	return data, nil
}

func (s *Service) Close(ctx context.Context, actor collaboration.Actor) (storage.CloseResult, bool, error) {
	result, closed, err := s.repo.CloseRoom(ctx, actor)
	if err != nil {
		return storage.CloseResult{}, false, fmt.Errorf("close editor room: %w", err)
	}
	return result, closed, nil
}

func (s *Service) HistoryBoundary(ctx context.Context, actor collaboration.Actor, boundary storage.HistoryBoundary) error {
	if err := s.repo.MarkHistoryBoundary(ctx, actor, boundary); err != nil {
		return fmt.Errorf("mark editor history boundary: %w", err)
	}
	return nil
}

func (s *Service) DisconnectHistory(ctx context.Context, actor collaboration.Actor, client string, through int64) error {
	if err := s.repo.DisconnectHistory(ctx, actor, client, through); err != nil {
		return fmt.Errorf("seal disconnected history group: %w", err)
	}
	return nil
}

func Info(stored storage.Room) Metadata {
	return Metadata{ID: stored.ID, Alias: stored.Alias, Status: stored.Status, CreatedAt: stored.CreatedAt, AdmissionLocked: stored.AdmissionLocked}
}

func roomURL(roomAlias string) string { return "/r/" + roomAlias }

func reviewerLink(roomAlias, secret string) ReviewerLink {
	return ReviewerLink{Secret: secret, URL: roomURL(roomAlias) + "#reviewer=" + secret}
}

func displayName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrInvalidName
	}
	return name, nil
}
