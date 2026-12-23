package collaboration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

const (
	MaxSequence   = 1<<53 - 1
	MaxSyncPage   = 100
	maxNameLength = 40
)

var (
	ErrIdempotencyConflict = errors.New("batch ID reused with another payload")
	ErrInvalidChanges      = errors.New("invalid changeset")
	ErrBatchTooLarge       = errors.New("batch exceeds room limit")
	ErrDocumentTooLarge    = errors.New("document exceeds room limit")
	ErrMissingBatch        = errors.New("batch not found")
	ErrInvalidCursor       = errors.New("invalid event cursor")
	ErrBeforeJoin          = errors.New("cursor precedes editor client floor")
	ErrStateConflict       = errors.New("room metadata changed")
	ErrInvalidMetadata     = errors.New("invalid room metadata")
)

const (
	LegacyProtocol    = 1
	ExecutionProtocol = 2
	ClassroomProtocol = 3
)

var ErrUpgradeRequired = errors.New("client protocol upgrade required")

type Actor struct {
	Alias string
	Token access.Digest
}

type Edit struct {
	Changes         json.RawMessage `json:"changes"`
	InputKind       string          `json:"input_kind,omitempty"`
	ClientElapsedMS *int64          `json:"client_elapsed_ms,omitempty"`
	InternalCopy    *bool           `json:"internal_copy_hint,omitempty"`
}

type BatchRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	BatchID         string `json:"batch_id"`
	ClientID        string `json:"client_id"`
	BaseRevision    int64  `json:"base_revision"`
	Updates         []Edit `json:"updates"`
	DeliveryHint    string `json:"delivery_hint,omitempty"`
}

// EditAdmission holds a place through commit. The returned function releases it
// and receives the outcome of the transaction.
type EditAdmission func() (finish func(committed bool), err error)

type Batch struct {
	BatchRequest
	Fingerprint [sha256.Size]byte
	Size        int
	Admit       EditAdmission
}

type Receipt struct {
	BatchID              string `json:"batch_id"`
	ClientID             string `json:"client_id"`
	OriginalBaseRevision int64  `json:"original_base_revision"`
	BaseRevision         int64  `json:"base_revision"`
	LastRevision         int64  `json:"last_revision"`
	EventSeq             int64  `json:"event_seq"`
}

type BatchResult struct {
	Receipt   Receipt
	Duplicate bool
}

type CanonicalEdit struct {
	BaseRevision  int64  `json:"base_revision"`
	LastRevision  int64  `json:"last_revision"`
	ClientID      string `json:"client_id"`
	ParticipantID string `json:"participant_id"`
	BatchID       string `json:"batch_id"`
	Updates       []Edit `json:"updates"`
	DeliveryHint  string `json:"delivery_hint,omitempty"`
}

type Event struct {
	ProtocolVersion int             `json:"protocol_version"`
	EventSeq        int64           `json:"event_seq"`
	Type            string          `json:"type"`
	RecordedAt      time.Time       `json:"recorded_at"`
	Payload         json.RawMessage `json:"payload"`
}

type SyncPage struct {
	ProtocolVersion int     `json:"-"`
	TrackConnection bool    `json:"-"`
	Events          []Event `json:"events"`
	NextEventSeq    int64   `json:"next_event_seq"`
	HeadRevision    int64   `json:"head_revision"`
	HeadEventSeq    int64   `json:"head_event_seq"`
	HasMore         bool    `json:"has_more"`
}

type Document struct {
	Text     string `json:"text"`
	Language string `json:"language"`
	Revision int64  `json:"revision"`
	EventSeq int64  `json:"event_seq"`
}

type RenameResult struct {
	DisplayName   string `json:"display_name"`
	EventSeq      int64  `json:"event_seq"`
	ParticipantID string `json:"-"`
}

type Repository interface {
	CommitBatch(context.Context, Actor, Batch) (BatchResult, error)
	ReadReceipt(context.Context, Actor, string, string) (Receipt, error)
	ReadSync(context.Context, Actor, string, int64, int) (SyncPage, error)
	ReadDocument(context.Context, Actor) (Document, error)
	ChangeLanguage(context.Context, Actor, string, int64) (Document, error)
	RenameParticipant(context.Context, Actor, string) (RenameResult, error)
}

type Service struct{ repo Repository }

func NewService(repo Repository) *Service { return &Service{repo: repo} }

func (s *Service) PushBatch(ctx context.Context, actor Actor, req BatchRequest) (Receipt, error) {
	result, err := s.PushBatchResult(ctx, actor, req, nil)
	return result.Receipt, err
}

func (s *Service) PushBatchResult(ctx context.Context, actor Actor, req BatchRequest, admit EditAdmission) (BatchResult, error) {
	batch, err := prepareBatch(req)
	if err != nil {
		return BatchResult{}, err
	}
	batch.Admit = admit
	result, err := s.repo.CommitBatch(ctx, actor, batch)
	if err != nil {
		return BatchResult{}, fmt.Errorf("commit editor batch: %w", err)
	}
	return result, nil
}

func prepareBatch(req BatchRequest) (Batch, error) {
	if (req.ProtocolVersion < LegacyProtocol || req.ProtocolVersion > ClassroomProtocol) || req.BaseRevision < 0 || req.BaseRevision > MaxSequence || len(req.Updates) == 0 {
		return Batch{}, ErrInvalidRequest
	}
	input := req
	input.Updates = make([]Edit, len(req.Updates))
	for i, op := range req.Updates {
		if _, err := changeset.Decode(op.Changes); err != nil {
			return Batch{}, fmt.Errorf("original edit %d: %w: %w", i, ErrInvalidChanges, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(op.Changes))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil || !json.Valid(op.Changes) {
			return Batch{}, ErrInvalidChanges
		}
		canonical, err := json.Marshal(value)
		if err != nil {
			return Batch{}, fmt.Errorf("encode original edit %d: %w", i, err)
		}
		input.Updates[i] = op
		input.Updates[i].Changes = canonical
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return Batch{}, fmt.Errorf("encode original batch: %w", err)
	}
	// Keep the incoming operation shape for canonical echo.
	return Batch{BatchRequest: req, Fingerprint: sha256.Sum256(encoded), Size: len(encoded)}, nil
}

func (s *Service) Receipt(ctx context.Context, actor Actor, clientID, batchID string) (Receipt, error) {
	result, err := s.repo.ReadReceipt(ctx, actor, clientID, batchID)
	if err != nil {
		return Receipt{}, fmt.Errorf("read editor receipt: %w", err)
	}
	return result, nil
}

func (s *Service) Sync(ctx context.Context, actor Actor, clientID string, after int64, limit int) (SyncPage, error) {
	if after < 0 || after > MaxSequence || limit < 1 || limit > MaxSyncPage {
		return SyncPage{}, ErrInvalidCursor
	}
	result, err := s.repo.ReadSync(ctx, actor, clientID, after, limit)
	if err != nil {
		return SyncPage{}, fmt.Errorf("read editor catch-up: %w", err)
	}
	return result, nil
}

func (s *Service) Document(ctx context.Context, actor Actor) (Document, error) {
	doc, err := s.repo.ReadDocument(ctx, actor)
	if err != nil {
		return Document{}, fmt.Errorf("read editor document: %w", err)
	}
	return doc, nil
}

func (s *Service) SetLanguage(ctx context.Context, actor Actor, language string, expected int64) (Document, error) {
	if language == "" || expected < 0 || expected > MaxSequence {
		return Document{}, ErrInvalidMetadata
	}
	doc, err := s.repo.ChangeLanguage(ctx, actor, language, expected)
	if err != nil {
		return Document{}, fmt.Errorf("change document language: %w", err)
	}
	return doc, nil
}

func (s *Service) Rename(ctx context.Context, actor Actor, raw string) (RenameResult, error) {
	name := strings.TrimSpace(raw)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return RenameResult{}, ErrInvalidMetadata
	}
	result, err := s.repo.RenameParticipant(ctx, actor, name)
	if err != nil {
		return RenameResult{}, fmt.Errorf("rename editor participant: %w", err)
	}
	return result, nil
}
