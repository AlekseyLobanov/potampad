package storage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

const (
	feedEdit       = "edit"
	feedRun        = "run"
	feedNote       = "note"
	feedNoteChange = "note_change"
)

type ReviewItem struct {
	Interval  *history.ContextInterval `json:"interval,omitempty"`
	Kind      string                   `json:"kind"`
	Group     *history.SealedGroup     `json:"group,omitempty"`
	Open      *history.PendingGroup    `json:"pending_group,omitempty"`
	Run       *HistoryRun              `json:"run,omitempty"`
	Note      *history.ReviewNote      `json:"note,omitempty"`
	Revision  *history.Revision        `json:"revision_detail,omitempty"`
	Episode   *history.GroupSummary    `json:"episode,omitempty"`
	At        time.Time                `json:"recorded_at"`
	Event     int64                    `json:"event_seq"`
	reviewNum int64
	number    int64
	author    string
}

type ReviewPage struct {
	Event       int64        `json:"through_event_seq"`
	Review      int64        `json:"through_review_seq"`
	Items       []ReviewItem `json:"items"`
	Next        int64        `json:"next"`
	HasMore     bool         `json:"has_more"`
	AnchorFound bool         `json:"anchor_found,omitempty"`
	ListVersion string       `json:"list_version,omitempty"`
}

func nextReviewSeq(ctx context.Context, tx *sql.Tx, roomID string) (int64, error) {
	var seq int64
	if err := tx.QueryRowContext(ctx, `
UPDATE rooms SET review_seq=review_seq+1 WHERE id=$1 AND review_seq<$2 RETURNING review_seq`,
		roomID, collaboration.MaxSequence).Scan(&seq); err != nil {
		return 0, fmt.Errorf("advance room review sequence: %w", err)
	}
	return seq, nil
}

func setReviewCut(ctx context.Context, tx *sql.Tx, cut *historyCut, through *int64) error {
	if err := tx.QueryRowContext(ctx, "SELECT review_seq FROM rooms WHERE id=$1", cut.state.Room.ID).Scan(&cut.review); err != nil {
		return fmt.Errorf("read room review sequence: %w", err)
	}
	if through != nil {
		if *through < 0 || *through > cut.review {
			return collaboration.ErrInvalidCursor
		}
		cut.review = *through
	}
	return nil
}

func (s *Rooms) reviewList(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (ReviewPage, error) {
	page := ReviewPage{Event: cut.event, Review: cut.review, Items: []ReviewItem{}}
	items, err := reviewListItems(ctx, tx, cut, q)
	if err != nil {
		return page, err
	}
	if q.Detail == "episodes" && q.Filter != feedRun {
		episodes := combineEpisodes(items, nil)
		if len(episodes) < len(items) {
			distant, err := s.episodeBreaks(ctx, tx, cut)
			if err != nil {
				return page, err
			}
			if len(distant) > 0 {
				episodes = combineEpisodes(items, distant)
			}
		}
		items = episodes
		slices.SortFunc(items, compareReviewItem)
	}
	items = filterReviewList(items, q)
	if q.ListVersion {
		version, err := filteredReviewVersion(items, q.CompactRuns)
		if err != nil {
			return page, err
		}
		page.ListVersion = version
	}
	if q.AnchorItem != "" {
		index := reviewAnchorIndex(items, q.AnchorItem)
		if index < 0 {
			return page, nil
		}
		page.AnchorFound = true
		q.After = int64(max(0, len(items)-1-index-q.Limit/2))
	}
	if q.After > int64(len(items)) || q.After < 0 {
		return page, collaboration.ErrInvalidCursor
	}
	end := min(q.After+int64(q.Limit), int64(len(items)))
	// The cursor counts items from the newest end of the pinned, filtered list.
	for i := int64(len(items)) - q.After - 1; i >= int64(len(items))-end; i-- {
		page.Items = append(page.Items, items[i])
	}
	page.Next, page.HasMore = end, end < int64(len(items))
	if err := populateReviewPage(ctx, tx, cut, page.Items, q.CompactRuns); err != nil {
		return page, err
	}
	return page, projectListAuthors(ctx, tx, cut.state.Room.ID, page.Items)
}

func filterReviewList(items []ReviewItem, q history.Query) []ReviewItem {
	return slices.DeleteFunc(items, func(item ReviewItem) bool {
		if (q.Start != nil && item.At.Before(*q.Start)) || (q.End != nil && item.At.After(*q.End)) {
			return true
		}
		matchesKind := q.Filter == "" || q.Filter == item.Kind ||
			(q.Filter == history.ReviewFilterNotes && (item.Kind == feedNote || item.Kind == feedNoteChange))
		return !matchesKind || (q.Author != "" && item.author != q.Author)
	})
}

// The filtered projection contains the order and mutable fields of every row.
// Detailed revision facts and projected event authors are immutable at the event.
func filteredReviewVersion(items []ReviewItem, compactRuns bool) (string, error) {
	hash := sha256.New()
	// Compact and full run rows use different response representations.
	_, _ = hash.Write(strconv.AppendBool(nil, compactRuns))
	encoder := json.NewEncoder(hash)
	var revision [1 + 4*binary.MaxVarintLen64]byte
	for _, item := range items {
		if item.Revision != nil {
			// A persisted revision is immutable and identified by its event
			// and number. Keep the ordering timestamp in the projection.
			// The zero tag introduces four self-delimiting values.
			record := binary.AppendVarint(revision[:1], item.Event)
			record = binary.AppendVarint(record, item.Revision.Number)
			record = binary.AppendVarint(record, item.At.Unix())
			record = binary.AppendVarint(record, int64(item.At.Nanosecond()))
			_, _ = hash.Write(record)
			continue
		}
		if err := encoder.Encode(item); err != nil {
			return "", fmt.Errorf("encode filtered review row: %w", err)
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func reviewAnchorIndex(items []ReviewItem, key string) int {
	index := slices.IndexFunc(items, func(item ReviewItem) bool {
		switch {
		case item.Run != nil:
			return item.Run.RunID == key
		case item.Interval != nil:
			return item.Interval.ID == key
		case item.Note != nil && item.Kind == feedNote:
			return "note-"+item.Note.ID == key
		case item.Note != nil:
			return "note_change-"+strconv.FormatInt(item.Note.Seq, 10) == key
		}
		return false
	})
	if index >= 0 {
		return index
	}
	revision, err := strconv.ParseInt(key, 10, 64)
	if err != nil || revision <= 0 {
		return -1
	}
	return slices.IndexFunc(items, func(item ReviewItem) bool {
		switch {
		case item.Revision != nil:
			return item.Revision.Number == revision
		case item.Group != nil:
			return item.Group.FirstRevision <= revision && revision <= item.Group.LastRevision
		case item.Open != nil:
			return item.Open.FirstRevision <= revision && revision <= item.Open.LastRevision
		case item.Episode != nil:
			return item.Episode.FirstRevision <= revision && revision <= item.Episode.LastRevision
		}
		return false
	})
}

func reviewListItems(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) ([]ReviewItem, error) {
	items := make([]ReviewItem, 0)
	if q.Filter == "" || q.Filter == feedEdit {
		var err error
		items, err = listEdits(ctx, tx, cut, q.Detail)
		if err != nil {
			return nil, err
		}
	}
	if q.Filter == "" || q.Filter == feedRun || q.Filter == feedEdit && q.Detail == "episodes" {
		runs, err := readRunOrder(ctx, tx, cut)
		if err != nil {
			return nil, err
		}
		for i := range runs {
			run := &runs[i]
			items = append(items, ReviewItem{
				Kind: feedRun, Run: run, At: run.StartedAt,
				Event: run.StartSeq, number: run.Revision, author: run.ParticipantID,
			})
		}
	}
	if q.Filter != feedRun {
		journal, err := readReviewNotes(ctx, tx, cut)
		if err != nil {
			return nil, err
		}
		for _, note := range latestReviewNotes(journal) {
			items = append(items, ReviewItem{
				Kind: feedNote, Note: &note,
				At: note.AnchorAt, Event: note.Event, number: note.Revision, reviewNum: note.Seq, author: note.Author,
			})
		}
		for _, note := range journal {
			if note.Version > 1 {
				items = append(items, ReviewItem{
					Kind: feedNoteChange, Note: &note,
					At: note.RecordedAt, Event: note.Event, number: note.Revision, reviewNum: note.Seq, author: note.Editor,
				})
			}
		}
		if q.Filter == "" || q.Filter == "context" {
			intervals, err := readReviewIntervals(ctx, tx, cut)
			if err != nil {
				return nil, err
			}
			for _, interval := range intervals {
				items = append(items, ReviewItem{
					Kind: "context", Interval: &interval,
					At: interval.ObservedAt, reviewNum: interval.Seq, author: interval.Participant,
				})
			}
		}
	}
	slices.SortFunc(items, compareReviewItem)
	return items, nil
}

func compareReviewItem(a, b ReviewItem) int {
	if order := a.At.Compare(b.At); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Event, b.Event); order != 0 {
		return order
	}
	if order := cmp.Compare(a.number, b.number); order != 0 {
		return order
	}
	return cmp.Compare(a.reviewNum, b.reviewNum)
}

func readRunOrder(ctx context.Context, tx *sql.Tx, cut historyCut) ([]HistoryRun, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT run.id,run.start_seq,run.revision,run.started_at,run.participant_id,run.language,
       finish.recorded_at,CASE WHEN finish.seq IS NOT NULL THEN COALESCE(run.status,'') ELSE '' END,
       COALESCE(start.payload->>'author_display_name','')
FROM execution_runs run
JOIN room_events start ON start.room_id=run.room_id AND start.seq=run.start_seq
LEFT JOIN room_events finish ON finish.room_id=run.room_id AND finish.seq=run.finish_seq AND finish.seq<=$2
WHERE run.room_id=$1 AND run.start_seq<=$2`,
		cut.state.Room.ID, cut.event)
	if err != nil {
		return nil, fmt.Errorf("read run anchors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var result []HistoryRun
	for rows.Next() {
		var run HistoryRun
		var at timestampValue
		var finished *timestampValue
		if err := rows.Scan(&run.RunID, &run.StartSeq, &run.Revision, &at, &run.ParticipantID, &run.Language,
			&finished, &run.Status, &run.AuthorDisplayName); err != nil {
			return nil, fmt.Errorf("scan run anchor: %w", err)
		}
		run.StartedAt = at.Time
		if finished != nil {
			run.FinishedAt = &finished.Time
		}
		result = append(result, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate run anchors: %w", err)
	}
	return result, nil
}

func populateReviewPage(ctx context.Context, tx *sql.Tx, cut historyCut, items []ReviewItem, compactRuns bool) error {
	var revisions []*history.Revision
	for i := range items {
		item := &items[i]
		switch {
		case item.Run != nil && !compactRuns:
			run := item.Run
			values, err := reviewRuns(ctx, tx, cut, history.Query{After: run.Revision, AfterEvent: run.StartSeq - 1, Limit: 1})
			if err != nil {
				return err
			}
			if len(values) == 0 || values[0].StartSeq != run.StartSeq {
				return fmt.Errorf("missing listed history run: %w", errDatabase)
			}
			item.Run = &values[0]
		case item.Revision != nil:
			revisions = append(revisions, item.Revision)
		}
	}
	slices.SortFunc(revisions, func(a, b *history.Revision) int { return cmp.Compare(a.Number, b.Number) })
	for len(revisions) > 0 {
		count := 1
		for count < len(revisions) && revisions[count].Number == revisions[count-1].Number+1 {
			count++
		}
		facts, err := reviewFacts(ctx, tx, cut, revisions[0].Number-1, revisions[count-1].Number)
		if err != nil {
			return err
		}
		for i, fact := range facts {
			*revisions[i] = fact.revision
		}
		revisions = revisions[count:]
	}
	return nil
}

func listEdits(ctx context.Context, tx *sql.Tx, cut historyCut, detail string) ([]ReviewItem, error) {
	if detail == "revisions" {
		return listRevisionOrder(ctx, tx, cut)
	}
	groups, err := reviewGroups(ctx, tx, cut, history.Query{Limit: int(cut.revision)})
	if err != nil {
		return nil, err
	}
	items := make([]ReviewItem, 0, len(groups.Groups)+1)
	for i := range groups.Groups {
		group := &groups.Groups[i]
		items = append(items, ReviewItem{
			Kind: feedEdit, Group: group,
			At: group.EndedAt, number: group.LastRevision, author: group.Author,
		})
	}
	if group := groups.Pending; group != nil {
		items = append(items, ReviewItem{
			Kind: feedEdit, Open: group,
			At: group.UpdatedAt, number: group.LastRevision, author: group.Author,
		})
	}
	if len(items) == 0 {
		return items, nil
	}
	return items, assignListEvents(ctx, tx, cut, items)
}

func listRevisionOrder(ctx context.Context, tx *sql.Tx, cut historyCut) ([]ReviewItem, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT b.base_revision,b.last_revision,b.event_seq,e.participant_id,e.recorded_at
FROM edit_batches b JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq<=$2`, cut.state.Room.ID, cut.event)
	if err != nil {
		return nil, fmt.Errorf("read revision anchors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []ReviewItem
	for rows.Next() {
		var base, last, event int64
		var author string
		var at timestampValue
		if err := rows.Scan(&base, &last, &event, &author, &at); err != nil {
			return nil, fmt.Errorf("scan revision range: %w", err)
		}
		for rev := base + 1; rev <= last; rev++ {
			items = append(items, ReviewItem{
				Kind: feedEdit, Revision: &history.Revision{Number: rev},
				At: at.Time, Event: event, number: rev, author: author,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate revision anchors: %w", err)
	}
	return items, nil
}

func assignListEvents(ctx context.Context, tx *sql.Tx, cut historyCut, items []ReviewItem) error {
	rows, err := tx.QueryContext(ctx, `
SELECT last_revision,event_seq FROM edit_batches WHERE room_id=$1 AND event_seq<=$2 ORDER BY last_revision`,
		cut.state.Room.ID, cut.event)
	if err != nil {
		return fmt.Errorf("read review list event order: %w", err)
	}
	defer func() { _ = rows.Close() }()
	i := 0
	for rows.Next() && i < len(items) {
		var rev, seq int64
		if err := rows.Scan(&rev, &seq); err != nil {
			return fmt.Errorf("scan review list event order: %w", err)
		}
		for i < len(items) && items[i].number <= rev {
			items[i].Event = seq
			i++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate review list event order: %w", err)
	}
	if i != len(items) {
		return fmt.Errorf("incomplete review list event order: %w", errDatabase)
	}
	return nil
}

func combineEpisodes(items []ReviewItem, distant []int64) []ReviewItem {
	const pause = 8 * time.Second
	const maxSpan = 45 * time.Second
	out := make([]ReviewItem, 0, len(items))
	previousIndex := -1
	var anchors []int64
	for _, item := range items {
		if item.Kind == feedNote {
			anchors = append(anchors, item.number)
		}
	}
	slices.Sort(anchors)
	for _, item := range items {
		var summary *history.GroupSummary
		switch {
		case item.Group != nil:
			summary = &item.Group.GroupSummary
		case item.Open != nil:
			summary = &item.Open.GroupSummary
		}
		if summary == nil {
			if item.Kind == feedRun || item.Kind == feedNote {
				previousIndex = -1
			}
			out = append(out, item)
			continue
		}
		if previousIndex >= 0 {
			previous := &out[previousIndex]
			_, moved := slices.BinarySearch(distant, summary.FirstRevision)
			if episode := previous.Episode; episode != nil && !moved && previous.author == item.author &&
				episode.LastRevision+1 == summary.FirstRevision && summary.StartedAt.Sub(previous.At) <= pause &&
				item.At.Sub(episode.StartedAt) <= maxSpan && !containsNoteAnchor(anchors, episode.FirstRevision, summary.LastRevision) {
				episode.LastRevision = summary.LastRevision
				episode.Added += summary.Added
				episode.Deleted += summary.Deleted
				episode.OpCount += summary.OpCount
				previous.At, previous.Event, previous.number = item.At, item.Event, item.number
				continue
			}
		}
		episode := *summary
		episode.Type = "Episode"
		item.Episode, item.Group, item.Open = &episode, nil, nil
		previousIndex = len(out)
		out = append(out, item)
	}
	return out
}

func containsNoteAnchor(anchors []int64, first, last int64) bool {
	index, _ := slices.BinarySearch(anchors, first)
	return index < len(anchors) && anchors[index] < last
}

func projectListAuthors(ctx context.Context, tx *sql.Tx, roomID string, items []ReviewItem) error {
	targets := make(authorNames)
	for _, item := range items {
		switch {
		case item.Run != nil && item.Run.AuthorDisplayName == "":
			targets[authorPoint{event: item.Run.StartSeq}] = &item.Run.AuthorDisplayName
		case item.Group != nil:
			targets.addGroup(&item.Group.GroupSummary)
		case item.Open != nil:
			targets.addGroup(&item.Open.GroupSummary)
		case item.Episode != nil:
			targets.addGroup(item.Episode)
		}
	}
	return targets.project(ctx, tx, roomID)
}

func readReviewData(ctx context.Context, tx *sql.Tx, cut historyCut) (history.ReviewData, error) {
	journal, err := readReviewNotes(ctx, tx, cut)
	if err != nil {
		return history.ReviewData{}, err
	}
	return projectReviewData(ctx, tx, cut, journal)
}

func projectReviewData(ctx context.Context, tx *sql.Tx, cut historyCut, journal []history.ReviewNote) (history.ReviewData, error) {
	intervals, err := readReviewIntervals(ctx, tx, cut)
	if err != nil {
		return history.ReviewData{}, err
	}
	changes := []history.ReviewNote{}
	for _, note := range journal {
		if note.Version > 1 {
			changes = append(changes, note)
		}
	}
	return history.ReviewData{
		Event: cut.event, Review: cut.review, Notes: latestReviewNotes(journal),
		Changes: changes, Intervals: intervals,
	}, nil
}
