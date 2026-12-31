package export

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

type Boundary struct {
	EventSeq  int64  `json:"through_event_seq"`
	ReviewSeq int64  `json:"through_review_seq"`
	Revision  int64  `json:"through_revision"`
	Status    string `json:"room_status_at_cut"`
}

type Document struct {
	Revision int64  `json:"revision"`
	Text     string `json:"text"`
	Language string `json:"language"`
}

type Participant struct {
	ID                 string `json:"id"`
	InitialDisplayName string `json:"initial_display_name"`
	DisplayNameAtCut   string `json:"display_name_at_cut"`
}

type Edit struct {
	Revision        int64                      `json:"revision"`
	Changes         []changeset.PortableChange `json:"changes"`
	InputKind       string                     `json:"input_kind"`
	InputKindSource string                     `json:"input_kind_source"`
}

type Event struct {
	Seq           int64     `json:"seq"`
	Type          string    `json:"type"`
	RecordedAt    time.Time `json:"recorded_at"`
	ParticipantID string    `json:"participant_id,omitempty"`
	ActorRole     string    `json:"actor_role,omitempty"`
	Payload       any       `json:"payload,omitempty"`
	Updates       []Edit    `json:"updates,omitempty"`
}

const FormatVersion = 2

type Room struct {
	Alias     string     `json:"alias"`
	CreatedAt time.Time  `json:"created_at"`
	StartedAt *time.Time `json:"started_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

type ReviewData struct {
	history.ReviewData
	NoteVersions []history.ReviewNote `json:"note_versions"`
}

type Summary struct {
	ParticipantCount        int    `json:"participant_count"`
	RevisionCount           int64  `json:"revision_count"`
	EventCount              int64  `json:"event_count"`
	ExecutionCount          int64  `json:"execution_count"`
	CompletedExecutionCount int64  `json:"completed_execution_count"`
	PasteCount              int64  `json:"paste_count"`
	NoteCount               int    `json:"note_count"`
	EventSpanMS             int64  `json:"event_span_ms"`
	InterviewDurationMS     *int64 `json:"interview_duration_ms"`
}

type Cut struct {
	Review              *ReviewData
	CreatedAt           time.Time
	StartedAt, ClosedAt *time.Time
	Summary             Summary
	ExportedAt          time.Time
	RoomID              string `json:"-"`
	Alias               string
	Boundary            Boundary
	Metadata            map[string]any
	Initial, Final      Document
	Participants        []Participant
	Events              []Event
	Groups              []history.SealedGroup
	Pending             *history.PendingGroup
}

type header struct {
	Review           *ReviewData           `json:"review"`
	Format           string                `json:"format"`
	FormatVersion    int                   `json:"format_version"`
	PositionEncoding string                `json:"position_encoding"`
	LineEnding       string                `json:"line_ending"`
	ExportedAt       time.Time             `json:"exported_at"`
	Cut              Boundary              `json:"cut"`
	Room             Room                  `json:"room"`
	Summary          Summary               `json:"summary"`
	Metadata         map[string]any        `json:"policy"`
	Initial          Document              `json:"initial_document"`
	Final            Document              `json:"final_document"`
	Pending          *history.PendingGroup `json:"pending_group"`
}

func Write(ctx context.Context, dst io.Writer, cut Cut, signers ...*Signer) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("start history export: %w", err)
	}
	dst, finish := signedWriter(dst, historyDomain, signers...)
	h := header{
		Review: cut.Review,
		Format: "potampad-history", FormatVersion: FormatVersion, PositionEncoding: "utf-16", LineEnding: "LF",
		ExportedAt: cut.ExportedAt, Cut: cut.Boundary, Room: Room{Alias: cut.Alias, CreatedAt: cut.CreatedAt, StartedAt: cut.StartedAt, ClosedAt: cut.ClosedAt},
		Summary:  cut.Summary,
		Metadata: cut.Metadata, Initial: cut.Initial, Final: cut.Final, Pending: cut.Pending,
	}
	prefix, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("encode history header: %w", err)
	}
	if _, err := dst.Write(prefix[:len(prefix)-1]); err != nil {
		return fmt.Errorf("write history header: %w", err)
	}
	if err := writeItems(ctx, dst, "participants", cut.Participants); err != nil {
		return err
	}
	if err := writeItems(ctx, dst, "events", cut.Events); err != nil {
		return err
	}
	if err := writeItems(ctx, dst, "groups", cut.Groups); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("finish history export: %w", err)
	}
	if err := finish(); err != nil {
		return fmt.Errorf("finish history export: %w", err)
	}
	return nil
}

func writeItems[T any](ctx context.Context, dst io.Writer, name string, items []T) error {
	if _, err := fmt.Fprintf(dst, ",%q:[", name); err != nil {
		return fmt.Errorf("open history %s: %w", name, err)
	}
	encoder := json.NewEncoder(dst)
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("write history %s: %w", name, err)
		}
		if i > 0 {
			if _, err := io.WriteString(dst, ","); err != nil {
				return fmt.Errorf("separate history %s: %w", name, err)
			}
		}
		if err := encoder.Encode(item); err != nil {
			return fmt.Errorf("encode history %s item %d: %w", name, i, err)
		}
	}
	if _, err := io.WriteString(dst, "]"); err != nil {
		return fmt.Errorf("finish history %s: %w", name, err)
	}
	return nil
}
