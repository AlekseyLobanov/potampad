package history

import "time"

type NoteCreate struct {
	Text     string `json:"text"`
	Revision int64  `json:"revision"`
	Event    *int64 `json:"event_seq,omitempty"`
	Live     bool   `json:"live,omitempty"`
}

type NoteUpdate struct {
	Text            string `json:"text"`
	ExpectedVersion int64  `json:"expected_version"`
}

type ReviewNote struct {
	ID         string    `json:"id"`
	Version    int64     `json:"version"`
	Seq        int64     `json:"review_seq"`
	Revision   int64     `json:"revision"`
	Event      int64     `json:"event_seq"`
	AnchorAt   time.Time `json:"anchor_at"`
	RecordedAt time.Time `json:"recorded_at"`
	Author     string    `json:"author_id"`
	AuthorName string    `json:"author_name"`
	Editor     string    `json:"editor_id"`
	EditorName string    `json:"editor_name"`
	Text       string    `json:"text"`
	Before     string    `json:"before,omitempty"`
}

type ContextSignal struct {
	ClientID  string `json:"client_id"`
	Sequence  int64  `json:"sequence"`
	Initial   bool   `json:"initial"`
	Hidden    bool   `json:"page_hidden"`
	Unfocused bool   `json:"window_unfocused"`
}

type ContextInterval struct {
	ClientID    string     `json:"client_id"`
	ID          string     `json:"id"`
	Participant string     `json:"participant_id"`
	DisplayName string     `json:"display_name"`
	Kind        string     `json:"kind"`
	Source      string     `json:"source"`
	ObservedAt  time.Time  `json:"observed_at"`
	Start       *time.Time `json:"started_at"`
	End         *time.Time `json:"ended_at"`
	Finished    bool       `json:"finished"`
	Seq         int64      `json:"review_seq"`
}

type ReviewData struct {
	Event     int64             `json:"through_event_seq"`
	Review    int64             `json:"through_review_seq"`
	Notes     []ReviewNote      `json:"notes"`
	Changes   []ReviewNote      `json:"note_changes"`
	Intervals []ContextInterval `json:"intervals"`
}
