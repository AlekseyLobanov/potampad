package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/analytics"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

var ErrRevisionNotFound = errors.New("revision not found")

type historyCut struct {
	event, revision, review int64
	state                   RoomAccess
}

func (s *Rooms) ReviewHistory(ctx context.Context, actor collaboration.Actor, q history.Query) (_ any, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("history", time.Now(), &metricsErr)
	}
	return s.readHistoryWithCut(ctx, q, func(tx *sql.Tx) (historyCut, error) { return s.reviewCut(ctx, tx, actor, q.Through) })
}

func (s *Rooms) readHistoryWithCut(ctx context.Context, q history.Query, read func(*sql.Tx) (historyCut, error)) (any, error) {
	for {
		value, err := func() (any, error) {
			tx, err := s.beginRead(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback() }()
			cut, err := read(tx)
			if err != nil {
				return nil, err
			}
			return s.readHistoryView(ctx, tx, cut, q)
		}()
		retry, err := waitAnalytics(ctx, err)
		if !retry {
			return value, err
		}
	}
}

func (s *Rooms) readHistoryView(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (any, error) {
	switch q.View {
	case history.EventsView:
		return reviewEvents(ctx, tx, cut, q)
	case history.GroupsView:
		page, err := reviewGroups(ctx, tx, cut, q)
		if err != nil {
			return history.GroupsPage{}, err
		}
		targets := make(authorNames, len(page.Groups)+1)
		for i := range page.Groups {
			targets.addGroup(&page.Groups[i].GroupSummary)
		}
		if page.Pending != nil {
			targets.addGroup(&page.Pending.GroupSummary)
		}
		return page, targets.project(ctx, tx, cut.state.Room.ID)
	case history.RevisionsView:
		return reviewRevisions(ctx, tx, cut, q)
	case history.RevisionView:
		return reviewRevision(ctx, tx, cut, q.Revision, q.AtEvent)
	case history.DiffView:
		return reviewDiff(ctx, tx, cut, q)
	case history.AnalyticsView:
		return s.reviewAnalytics(ctx, tx, cut, q)
	case history.FeedView:
		return reviewFeed(ctx, tx, cut, q)
	case history.ReviewListView:
		if err := setReviewCut(ctx, tx, &cut, q.ThroughReview); err != nil {
			return ReviewPage{}, err
		}
		return s.reviewList(ctx, tx, cut, q)
	case history.ReviewDataView:
		if err := setReviewCut(ctx, tx, &cut, q.ThroughReview); err != nil {
			return history.ReviewData{}, err
		}
		return readReviewData(ctx, tx, cut)
	default:
		return nil, collaboration.ErrInvalidRequest
	}
}

func (s *Rooms) reviewCut(ctx context.Context, tx *sql.Tx, actor collaboration.Actor, through *int64) (historyCut, error) {
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return historyCut{}, err
	}
	if !state.Session.Rights.CanReview {
		return historyCut{}, access.ErrReviewerRequired
	}
	return resolveHistoryCut(ctx, tx, state, through)
}

func resolveHistoryCut(ctx context.Context, tx *sql.Tx, state RoomAccess, through *int64) (historyCut, error) {
	cut := historyCut{event: state.Document.EventSeq, revision: state.Document.Revision, review: collaboration.MaxSequence, state: state}
	if through == nil || *through == cut.event {
		return cut, nil
	}
	if *through < 1 || *through > cut.event {
		return historyCut{}, collaboration.ErrInvalidCursor
	}
	cut.event = *through
	revision, err := revisionAt(ctx, tx, state.Room.ID, cut.event)
	cut.revision = revision
	if err != nil {
		return historyCut{}, err
	}
	return cut, nil
}

func revisionAt(ctx context.Context, tx *sql.Tx, roomID string, event int64) (int64, error) {
	var revision int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT last_revision FROM edit_batches WHERE room_id=$1 AND event_seq<=$2 ORDER BY event_seq DESC LIMIT 1),0)", roomID, event).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read text revision at event cut: %w", err)
	}
	return revision, nil
}

type eventsPage struct {
	Through int64                 `json:"through_event_seq"`
	Events  []collaboration.Event `json:"events"`
	Next    int64                 `json:"next_after_event_seq"`
	HasMore bool                  `json:"has_more"`
}

func reviewEvents(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (eventsPage, error) {
	if q.After > cut.event {
		return eventsPage{}, collaboration.ErrInvalidCursor
	}
	state := cut.state
	state.Document.EventSeq, state.Document.Revision = cut.event, cut.revision
	page, err := readSyncEvents(ctx, tx, state, q.After, q.Limit)
	if err != nil {
		return eventsPage{}, err
	}
	return eventsPage{Through: cut.event, Events: page.Events, Next: page.NextEventSeq, HasMore: page.HasMore}, nil
}

func reviewRevision(ctx context.Context, tx *sql.Tx, cut historyCut, rev int64, at *int64) (collaboration.Document, error) {
	text, err := revisionText(ctx, tx, cut, rev)
	if err != nil {
		return collaboration.Document{}, err
	}
	id := cut.state.Room.ID
	event := int64(1)
	if rev > 0 {
		err := tx.QueryRowContext(ctx, `
SELECT event_seq FROM edit_batches WHERE room_id=$1 AND base_revision<$2 AND last_revision>=$2`, id, rev).Scan(&event)
		if err != nil {
			return collaboration.Document{}, fmt.Errorf("read revision event: %w", err)
		}
	}
	if at != nil {
		if *at < event || *at > cut.event {
			return collaboration.Document{}, collaboration.ErrInvalidCursor
		}
		if *at != event {
			found, err := revisionAt(ctx, tx, id, *at)
			if err != nil {
				return collaboration.Document{}, err
			}
			if found != rev {
				return collaboration.Document{}, collaboration.ErrInvalidCursor
			}
		}
		event = *at
	}
	language, err := languageAt(ctx, tx, id, event)
	if err != nil {
		return collaboration.Document{}, err
	}
	return collaboration.Document{Text: text, Language: language, Revision: rev, EventSeq: event}, nil
}

func revisionText(ctx context.Context, tx *sql.Tx, cut historyCut, rev int64) (string, error) {
	if rev < 0 || rev > cut.revision {
		return "", ErrRevisionNotFound
	}
	if rev == cut.state.Document.Revision {
		return cut.state.Document.Text, nil
	}
	text, _, err := readRevisionAndSuffix(ctx, tx, cut.state.Room.ID, cut.state.Room.Status == access.ClosedStatus, rev, rev)
	return text, err
}

func languageAt(ctx context.Context, tx *sql.Tx, roomID string, event int64) (string, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `
SELECT payload FROM room_events WHERE room_id=$1 AND seq<=$2 AND event_type IN ('room.created','document.language_changed')
ORDER BY seq DESC LIMIT 1`, roomID, event).Scan(&raw)
	if err != nil {
		return "", fmt.Errorf("read language metadata: %w", err)
	}
	var meta struct {
		Initial  string `json:"initial_language"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("decode language metadata: %w", err)
	}
	if meta.Language != "" {
		return meta.Language, nil
	}
	return meta.Initial, nil
}

func reviewDiff(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (history.DiffResult, error) {
	before, err := revisionText(ctx, tx, cut, q.FromRevision)
	if err != nil {
		return history.DiffResult{}, err
	}
	after, err := revisionText(ctx, tx, cut, q.Revision)
	if err != nil {
		return history.DiffResult{}, err
	}
	return history.DiffResult{FromRevision: q.FromRevision, ToRevision: q.Revision, Chunks: history.Diff(before, after)}, nil
}

func reviewRevisions(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (history.RevisionsPage, error) {
	last := min(cut.revision, q.After+int64(q.Limit))
	page := history.RevisionsPage{
		ThroughEventSeq: cut.event, Revisions: make([]history.Revision, 0, q.Limit),
		NextAfterRevision: q.After, HasMore: last < cut.revision,
	}
	if q.After >= last {
		return page, nil
	}
	facts, err := reviewFacts(ctx, tx, cut, q.After, last)
	if err != nil {
		return history.RevisionsPage{}, err
	}
	for _, fact := range facts {
		page.Revisions = append(page.Revisions, fact.revision)
		page.NextAfterRevision = fact.revision.Number
	}
	return page, nil
}

type revisionFact struct {
	revision history.Revision
	fact     analytics.Fact
}

func reviewFacts(ctx context.Context, tx *sql.Tx, cut historyCut, after, through int64) ([]revisionFact, error) {
	text, err := revisionText(ctx, tx, cut, after)
	if err != nil {
		return nil, err
	}
	// Facts need code-point counts, not a rebuilt document at every revision.
	// Keep one width vector through all batches and archive pages in this range.
	metrics, err := changeset.NewMetrics(text)
	if err != nil {
		return nil, fmt.Errorf("initialize revision metrics: %w", err)
	}
	var facts []revisionFact
	for cursor := after; cursor < through; {
		last := through
		if cut.state.Room.Status == access.ClosedStatus {
			last = min(last, cursor+archiveReadRevisions)
		}
		page, err := reviewFactPage(ctx, tx, cut, cursor, last, metrics)
		if err != nil {
			return nil, err
		}
		if facts == nil {
			facts = page
		} else {
			facts = append(facts, page...)
		}
		cursor = last
	}
	return facts, nil
}

func reviewFactPage(ctx context.Context, tx *sql.Tx, cut historyCut, after, through int64, metrics *changeset.Metrics) ([]revisionFact, error) {
	facts := make([]revisionFact, 0, through-after)
	err := visitRevisionBatches(ctx, tx, cut, after, through, func(batch revisionBatch) error {
		var err error
		facts, err = applyReviewBatch(batch, metrics, after, through, facts)
		return err
	})
	if err != nil {
		return nil, err
	}
	if int64(len(facts)) != through-after {
		return nil, fmt.Errorf("incomplete accepted revision range: %w", errDatabase)
	}
	return facts, nil
}

func visitRevisionBatches(ctx context.Context, tx *sql.Tx, cut historyCut, after, through int64, visit func(revisionBatch) error) error {
	archive, err := loadEventArchive(ctx, tx, cut.state.Room.Status == access.ClosedStatus,
		cut.state.Room.ID, after, through, archiveByRevision)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT b.base_revision,b.client_id,b.batch_id,e.seq,e.participant_id,e.recorded_at,e.payload,e.archive_first
FROM edit_batches b JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.last_revision>$2 AND b.base_revision<$3 ORDER BY b.base_revision`, cut.state.Room.ID, after, through)
	if err != nil {
		return fmt.Errorf("read accepted revision range: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		batch, err := readRevisionBatch(rows, archive)
		if err != nil {
			return err
		}
		if err := visit(batch); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate accepted revision range: %w", err)
	}
	return nil
}

type revisionBatch struct {
	base, event                  int64
	client, id, author, delivery string
	at                           time.Time
	edits                        []collaboration.Edit
}

func readRevisionBatch(rows *sql.Rows, archive eventArchive) (revisionBatch, error) {
	var b revisionBatch
	var at timestampValue
	var payload []byte
	var first sql.NullInt64
	err := rows.Scan(&b.base, &b.client, &b.id, &b.event, &b.author, &at, &payload, &first)
	if err != nil {
		return b, fmt.Errorf("scan revision batch: %w", err)
	}
	payload, err = archive.payload(first, b.event, payload)
	if err != nil {
		return b, err
	}
	var event collaboration.CanonicalEdit
	if err := json.Unmarshal(payload, &event); err != nil {
		return b, fmt.Errorf("decode revision batch: %w", err)
	}
	b.at, b.delivery, b.edits = at.Time, event.DeliveryHint, event.Updates
	return b, nil
}

func applyReviewBatch(batch revisionBatch, metrics *changeset.Metrics, after, through int64, facts []revisionFact) ([]revisionFact, error) {
	for i, edit := range batch.edits {
		rev := batch.base + int64(i) + 1
		if rev <= after || rev > through {
			continue
		}
		if rev != after+int64(len(facts))+1 {
			return nil, fmt.Errorf("history contains a gap: %w", errDatabase)
		}
		result, err := metrics.Apply(edit.Changes)
		if err != nil {
			return nil, fmt.Errorf("replay accepted revision metrics: %w", err)
		}
		fact := analytics.Fact{
			Revision: rev, EventSeq: batch.event, At: batch.at, Client: batch.client, BatchID: batch.id,
			Kind: edit.InputKind, Delivery: batch.delivery, ElapsedMS: edit.ClientElapsedMS, Added: result.Added, Deleted: result.Deleted,
			Before: result.Before, After: result.After, InternalCopy: edit.InternalCopy != nil && *edit.InternalCopy,
		}
		facts = append(facts, revisionFact{
			revision: history.Revision{Number: rev, EventSeq: batch.event, Author: batch.author, RecordedAt: batch.at, Added: result.Added, Deleted: result.Deleted},
			fact:     fact,
		})
	}
	return facts, nil
}

const reviewGroupPreallocation = 128

func reviewGroups(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (history.GroupsPage, error) {
	page := history.GroupsPage{ThroughEventSeq: cut.event, Groups: make([]history.SealedGroup, 0, min(q.Limit, reviewGroupPreallocation)), NextAfterRevision: q.After}
	rows, err := tx.QueryContext(ctx, `
SELECT first_revision,last_revision,participant_id,group_type,started_at,ended_at,end_reason,added_chars,deleted_chars,op_count
FROM history_groups WHERE room_id=$1 AND first_revision>$2 AND last_revision<=$3 AND ended_at IS NOT NULL AND COALESCE(sealed_review_seq,0)<=$5
ORDER BY first_revision LIMIT $4`, cut.state.Room.ID, q.After, cut.revision, q.Limit+1, cut.review)
	if err != nil {
		return history.GroupsPage{}, fmt.Errorf("read sealed history groups: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var group history.SealedGroup
		var start, end timestampValue
		err := rows.Scan(&group.FirstRevision, &group.LastRevision, &group.Author, &group.Type, &start, &end,
			&group.EndReason, &group.Added, &group.Deleted, &group.OpCount)
		if err != nil {
			return history.GroupsPage{}, fmt.Errorf("scan sealed history group: %w", err)
		}
		if len(page.Groups) == q.Limit {
			page.HasMore = true
			break
		}
		group.StartedAt, group.EndedAt = start.Time, end.Time
		page.Groups = append(page.Groups, group)
		page.NextAfterRevision = group.LastRevision
	}
	if err := rows.Close(); err != nil {
		return history.GroupsPage{}, fmt.Errorf("close history groups query: %w", err)
	}
	if err := rows.Err(); err != nil {
		return history.GroupsPage{}, fmt.Errorf("iterate history groups: %w", err)
	}
	page.Pending, err = reviewPending(ctx, tx, cut)
	return page, err
}

func reviewPending(ctx context.Context, tx *sql.Tx, cut historyCut) (*history.PendingGroup, error) {
	var group history.PendingGroup
	var start, last timestampValue
	err := tx.QueryRowContext(ctx, `
SELECT first_revision,last_revision,participant_id,group_type,started_at,last_edit_at,added_chars,deleted_chars,op_count
FROM (
  SELECT first_revision,last_revision,participant_id,group_type,started_at,last_edit_at,added_chars,deleted_chars,op_count,ended_at,sealed_review_seq
  FROM history_groups WHERE room_id=$1 AND first_revision<=$2 ORDER BY first_revision DESC LIMIT 1
) latest WHERE ended_at IS NULL OR last_revision>$2 OR COALESCE(sealed_review_seq,0)>$3`, cut.state.Room.ID, cut.revision, cut.review).
		Scan(&group.FirstRevision, &group.LastRevision, &group.Author, &group.Type, &start, &last, &group.Added, &group.Deleted, &group.OpCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pending history group: %w", err)
	}
	group.StartedAt, group.UpdatedAt = start.Time, last.Time
	if group.LastRevision > cut.revision {
		facts, err := reviewFacts(ctx, tx, cut, group.FirstRevision-1, cut.revision)
		if err != nil {
			return nil, err
		}
		group.Added, group.Deleted, group.OpCount = 0, 0, len(facts)
		for _, value := range facts {
			group.Added += value.fact.Added
			group.Deleted += value.fact.Deleted
			group.UpdatedAt = value.fact.At
		}
		group.LastRevision = cut.revision
	}
	return &group, nil
}
