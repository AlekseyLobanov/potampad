package storage

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

type FeedCursor struct {
	Revision int64 `json:"revision"`
	EventSeq int64 `json:"event_seq"`
}

type HistoryRun struct {
	RunID             string       `json:"run_id"`
	StartSeq          int64        `json:"start_seq"`
	Revision          int64        `json:"revision"`
	Language          string       `json:"language"`
	AuthorDisplayName string       `json:"author_display_name,omitempty"`
	ParticipantID     string       `json:"participant_id"`
	StartedAt         time.Time    `json:"started_at"`
	FinishedAt        *time.Time   `json:"finished_at"`
	Status            string       `json:"status,omitempty"`
	Result            *RunFinished `json:"result"`
}

type FeedItem struct {
	Kind  string                `json:"kind"`
	Group *history.SealedGroup  `json:"group,omitempty"`
	Open  *history.PendingGroup `json:"pending_group,omitempty"`
	Run   *HistoryRun           `json:"run,omitempty"`
}

type FeedPage struct {
	Through int64      `json:"through_event_seq"`
	Items   []FeedItem `json:"items"`
	Next    FeedCursor `json:"next"`
	HasMore bool       `json:"has_more"`
}

func (item FeedItem) cursor() FeedCursor {
	switch {
	case item.Run != nil:
		return FeedCursor{Revision: item.Run.Revision, EventSeq: item.Run.StartSeq}
	case item.Group != nil:
		return FeedCursor{Revision: item.Group.FirstRevision}
	default:
		return FeedCursor{Revision: item.Open.FirstRevision}
	}
}

func reviewFeed(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (FeedPage, error) {
	page := FeedPage{Through: cut.event, Next: FeedCursor{q.After, q.AfterEvent}, Items: []FeedItem{}}
	if q.After > cut.revision || q.AfterEvent > cut.event {
		return FeedPage{}, collaboration.ErrInvalidCursor
	}
	if !q.RunsOnly {
		groupsQuery := q
		groupsQuery.Limit++
		groups, err := reviewGroups(ctx, tx, cut, groupsQuery)
		if err != nil {
			return FeedPage{}, err
		}
		for i := range groups.Groups {
			page.Items = append(page.Items, FeedItem{Kind: feedEdit, Group: &groups.Groups[i]})
		}
		if groups.Pending != nil && groups.Pending.FirstRevision > q.After {
			page.Items = append(page.Items, FeedItem{Kind: feedEdit, Open: groups.Pending})
		}
	}
	runs, err := reviewRuns(ctx, tx, cut, q)
	if err != nil {
		return FeedPage{}, err
	}
	for i := range runs {
		page.Items = append(page.Items, FeedItem{Kind: feedRun, Run: &runs[i]})
	}
	slices.SortFunc(page.Items, func(a, b FeedItem) int {
		left, right := a.cursor(), b.cursor()
		if left.Revision != right.Revision {
			return cmp.Compare(left.Revision, right.Revision)
		}
		return cmp.Compare(left.EventSeq, right.EventSeq)
	})
	page.HasMore = len(page.Items) > q.Limit
	if page.HasMore {
		page.Items = page.Items[:q.Limit]
	}
	if len(page.Items) > 0 {
		page.Next = page.Items[len(page.Items)-1].cursor()
	}
	targets := make(authorNames)
	for _, item := range page.Items {
		switch {
		case item.Run != nil && item.Run.AuthorDisplayName == "":
			targets[authorPoint{event: item.Run.StartSeq}] = &item.Run.AuthorDisplayName
		case item.Group != nil:
			targets.addGroup(&item.Group.GroupSummary)
		case item.Open != nil:
			targets.addGroup(&item.Open.GroupSummary)
		}
	}
	return page, targets.project(ctx, tx, cut.state.Room.ID)
}

func reviewRuns(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) ([]HistoryRun, error) {
	const query = `
SELECT run.id,run.start_seq,run.revision,run.language,run.participant_id,run.started_at,finish.recorded_at,finish.payload,
       COALESCE(start.payload->>'author_display_name','')
FROM (
  SELECT room_id,id,start_seq,revision,language,participant_id,started_at,finish_seq
  FROM execution_runs
  WHERE room_id=$1 AND (revision,start_seq)>($2,$3) AND (revision,start_seq)<=($4,$5)
  ORDER BY revision,start_seq LIMIT $6
) run
JOIN room_events start ON start.room_id=run.room_id AND start.seq=run.start_seq
LEFT JOIN room_events finish ON finish.room_id=run.room_id AND finish.seq=run.finish_seq AND finish.seq<=$5
ORDER BY run.revision,run.start_seq`
	rows, err := tx.QueryContext(ctx, query, cut.state.Room.ID, q.After, q.AfterEvent, cut.revision, cut.event, q.Limit+1)
	if err != nil {
		return nil, fmt.Errorf("read historical runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var result []HistoryRun
	for rows.Next() {
		run, err := scanHistoryRun(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate historical runs: %w", err)
	}
	return result, nil
}

func scanHistoryRun(row *sql.Rows) (HistoryRun, error) {
	var run HistoryRun
	var started timestampValue
	var finished *timestampValue
	var output []byte
	if err := row.Scan(&run.RunID, &run.StartSeq, &run.Revision, &run.Language, &run.ParticipantID,
		&started, &finished, &output, &run.AuthorDisplayName); err != nil {
		return HistoryRun{}, fmt.Errorf("read historical run row: %w", err)
	}
	run.StartedAt = started.Time
	if output != nil && finished != nil {
		run.FinishedAt = &finished.Time
		if err := json.Unmarshal(output, &run.Result); err != nil {
			return HistoryRun{}, fmt.Errorf("decode recorded execution output: %w", err)
		}
	}
	return run, nil
}
