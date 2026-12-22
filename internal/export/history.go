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
	EventSeq int64  `json:"through_event_seq"`
	Revision int64  `json:"through_revision"`
	Status   string `json:"room_status_at_cut"`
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

type Cut struct {
	Review         *history.ReviewData
	ExportedAt     time.Time
	RoomID         string `json:"-"`
	Alias          string
	Boundary       Boundary
	Metadata       map[string]any
	Initial, Final Document
	Participants   []Participant
	Events         []Event
	Groups         []history.SealedGroup
	Pending        *history.PendingGroup
}

type header struct {
	Review           *history.ReviewData   `json:"review,omitempty"`
	Format           string                `json:"format"`
	FormatVersion    int                   `json:"format_version"`
	PositionEncoding string                `json:"position_encoding"`
	LineEnding       string                `json:"line_ending"`
	ExportedAt       time.Time             `json:"exported_at"`
	Cut              Boundary              `json:"cut"`
	Room             map[string]string     `json:"room"`
	Metadata         map[string]any        `json:"policy"`
	Initial          Document              `json:"initial_document"`
	Final            Document              `json:"final_document"`
	Pending          *history.PendingGroup `json:"pending_group"`
}

func Write(ctx context.Context, dst io.Writer, cut Cut) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("start history export: %w", err)
	}
	h := header{
		Review: cut.Review,
		Format: "potampad-history", FormatVersion: 1, PositionEncoding: "utf-16", LineEnding: "LF",
		ExportedAt: cut.ExportedAt, Cut: cut.Boundary, Room: map[string]string{"alias": cut.Alias},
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
	if _, err := io.WriteString(dst, "}\n"); err != nil {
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
