package history

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

// Replay applies canonical revisions in order to a known snapshot.
func Replay(text string, edits []json.RawMessage) (string, error) {
	for index, raw := range edits {
		result, err := changeset.Apply(text, raw)
		if err != nil {
			return "", fmt.Errorf("replay item %d: %w", index, err)
		}
		text = result.Text
	}
	return text, nil
}

type View uint8

const (
	EventsView View = iota
	GroupsView
	RevisionsView
	RevisionView
	DiffView
	AnalyticsView
	FeedView
	ReviewListView
	ReviewDataView
)

// ReviewFilterNotes selects notes and their edit history together.
const ReviewFilterNotes = "notes"

type Query struct {
	AfterEvent                      int64
	RunsOnly, CompactRuns           bool
	View                            View
	After, Revision, FromRevision   int64
	Through, AtEvent, ThroughReview *int64
	Detail, Filter, Author          string
	AnchorItem                      string
	ListVersion                     bool
	Limit, MaxPoints                int
	Start, End                      *time.Time
}

type Revision struct {
	Number     int64     `json:"revision"`
	EventSeq   int64     `json:"event_seq"`
	Author     string    `json:"author"`
	RecordedAt time.Time `json:"recorded_at"`
	Added      int       `json:"added"`
	Deleted    int       `json:"deleted"`
}

type RevisionsPage struct {
	ThroughEventSeq   int64      `json:"through_event_seq"`
	Revisions         []Revision `json:"revisions"`
	NextAfterRevision int64      `json:"next_after_revision"`
	HasMore           bool       `json:"has_more"`
}

type GroupSummary struct {
	FirstRevision     int64     `json:"first_revision"`
	LastRevision      int64     `json:"last_revision"`
	Author            string    `json:"author"`
	AuthorDisplayName string    `json:"author_display_name,omitempty"`
	Type              string    `json:"type"`
	StartedAt         time.Time `json:"started_at"`
	Added             int       `json:"added"`
	Deleted           int       `json:"deleted"`
	OpCount           int       `json:"op_count"`
}

type SealedGroup struct {
	GroupSummary
	EndedAt   time.Time `json:"ended_at"`
	EndReason string    `json:"end_reason"`
}

type PendingGroup struct {
	GroupSummary
	UpdatedAt time.Time `json:"updated_at"`
}

type GroupsPage struct {
	ThroughEventSeq   int64         `json:"through_event_seq"`
	Groups            []SealedGroup `json:"groups"`
	Pending           *PendingGroup `json:"pending_group"`
	NextAfterRevision int64         `json:"next_after_revision"`
	HasMore           bool          `json:"has_more"`
}
