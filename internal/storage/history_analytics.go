package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/analytics"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

type analyticsResponse struct {
	RangeStart       *time.Time             `json:"range_start_at"`
	RangeEnd         *time.Time             `json:"range_end_at"`
	Edits            []analytics.EditBucket `json:"edits"`
	Size             []analytics.SizePoint  `json:"size"`
	ThroughEventSeq  int64                  `json:"through_event_seq"`
	AlgorithmVersion string                 `json:"algorithm_version"`
	TimeBasis        string                 `json:"time_basis"`
	Thresholds       map[string]any         `json:"thresholds"`
	Buckets          []analytics.Bucket     `json:"buckets"`
	Markers          []analytics.Marker     `json:"markers"`
}

const maxAnalyticsRevisions = 20000

type timelineRange struct {
	first, last, left, right time.Time
}

func (s *Rooms) reviewAnalytics(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (analyticsResponse, error) {
	if s.analyticsCache == nil || !s.analyticsCache.stats.Config.Enabled {
		return s.calculateReviewAnalytics(ctx, tx, cut, q)
	}
	keyData, err := json.Marshal(struct {
		Room       string
		Cut        int64
		Start, End *time.Time
		Max        int
		Policy     settings.Analytics
	}{cut.state.Room.ID, cut.event, q.Start, q.End, q.MaxPoints, cut.state.Policy.Analytics.WithTimelineDefaults()})
	if err != nil {
		return analyticsResponse{}, fmt.Errorf("encode analytics cache key: %w", err)
	}
	key := "history:" + string(keyData)
	var cached analyticsResponse
	now := time.Now()
	if s.analyticsCache.get(key, now, &cached) {
		return cached, nil
	}
	finish, err := s.analyticsCache.claim(key)
	if err != nil {
		return analyticsResponse{}, err
	}
	defer finish()
	view, err := s.calculateReviewAnalytics(ctx, tx, cut, q)
	if err == nil {
		s.analyticsCache.putVersion(key, cut.state.Room.ID, cut.event, now, 0, view)
	}
	return view, err
}

func (s *Rooms) calculateReviewAnalytics(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (analyticsResponse, error) {
	policy := cut.state.Policy.Analytics.WithTimelineDefaults()
	view := newAnalyticsResponse(cut.event, policy)
	bounds, err := readTimelineRange(ctx, tx, cut, q)
	if err != nil || bounds.first.IsZero() {
		return view, err
	}
	view.RangeStart, view.RangeEnd = &bounds.first, &bounds.last
	if bounds.right.Before(bounds.left) {
		return view, nil
	}
	after, through, err := s.selectTimelineRevisions(ctx, tx, cut, bounds)
	if err != nil {
		return view, err
	}
	revisions, err := reviewFacts(ctx, tx, cut, after, through)
	if err != nil {
		return view, err
	}
	if len(revisions) > 0 && after == through-maxAnalyticsRevisions && revisions[0].fact.At.After(bounds.left) {
		bounds.left = revisions[0].fact.At
	}
	initial, err := timelineInitialSize(ctx, tx, cut, after, revisions)
	if err != nil {
		return view, err
	}
	facts := timelineFacts(revisions, bounds, &initial)
	view.Edits = analytics.EditSeries(facts, bounds.first, bounds.last, bounds.left, bounds.right,
		time.Duration(policy.EditsBucketSeconds)*time.Second, max(1, q.MaxPoints))
	view.Size = analytics.SizeSeries(facts, bounds.left, bounds.right, initial, q.MaxPoints)
	view.Buckets, view.Markers = analytics.Buckets(facts, max(1, q.MaxPoints)), analytics.Markers(facts, policy)
	return view, nil
}

func newAnalyticsResponse(event int64, p settings.Analytics) analyticsResponse {
	return analyticsResponse{
		ThroughEventSeq: event, AlgorithmVersion: p.Version, TimeBasis: "recorded_at and client_elapsed_ms",
		Thresholds: map[string]any{
			"version": p.Version, "large_addition_chars": p.LargeAdditionChars, "large_paste_chars": p.LargePasteChars,
			"rapid_input_chars": p.RapidInputChars, "rapid_input_window_ms": p.RapidInputWindow.Milliseconds(),
			"large_deletion_ratio": p.LargeDeletionRatio, "inactivity_ms": p.Inactivity.Milliseconds(),
			"edits_bucket_seconds": p.EditsBucketSeconds, "timeline_minor_tick_seconds": p.TimelineMinorTickSeconds,
			"timeline_major_tick_seconds": p.TimelineMajorTickSeconds,
		},
		Edits: []analytics.EditBucket{}, Size: []analytics.SizePoint{}, Buckets: []analytics.Bucket{}, Markers: []analytics.Marker{},
	}
}

func readTimelineRange(ctx context.Context, tx *sql.Tx, cut historyCut, q history.Query) (timelineRange, error) {
	var bounds timelineRange
	initial, err := revisionText(ctx, tx, cut, 0)
	if err != nil {
		return bounds, err
	}
	if initial != "" {
		bounds.first = cut.state.Room.CreatedAt
	} else {
		bounds.first, err = firstSubstantiveEdit(ctx, tx, cut)
		if err != nil || bounds.first.IsZero() {
			return bounds, err
		}
	}
	var last *timestampValue
	if err := tx.QueryRowContext(ctx, `
SELECT MAX(e.recorded_at) FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq<=$2`, cut.state.Room.ID, cut.event).Scan(&last); err != nil {
		return bounds, fmt.Errorf("read timeline edit bounds: %w", err)
	}
	bounds.last = bounds.first
	if last != nil && last.After(bounds.last) {
		bounds.last = last.Time
	}
	if cut.state.Room.Status == access.ClosedStatus {
		closed, err := readFinalRoom(ctx, tx, cut.state.Room.ID)
		if err != nil {
			return bounds, err
		}
		if closed.FinalEventSeq <= cut.event && !bounds.last.IsZero() && closed.ClosedAt.Before(bounds.last) {
			bounds.last = closed.ClosedAt
		}
	}
	bounds.left, bounds.right = bounds.first, bounds.last
	if q.Start != nil && q.Start.After(bounds.left) {
		bounds.left = *q.Start
	}
	if q.End != nil && q.End.Before(bounds.right) {
		bounds.right = *q.End
	}
	return bounds, nil
}

func firstSubstantiveEdit(ctx context.Context, tx *sql.Tx, cut historyCut) (time.Time, error) {
	// All revisions in a canonical batch share recorded_at. Its nonnegative
	// totals reveal whether any revision changed text without replaying it.
	var at timestampValue
	err := tx.QueryRowContext(ctx, `
SELECT e.recorded_at FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq<=$2 AND b.base_revision<$3
AND (b.added_chars>0 OR b.deleted_chars>0)
ORDER BY b.base_revision LIMIT 1`, cut.state.Room.ID, cut.event, cut.revision).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read first substantive edit: %w", err)
	}
	return at.Time, nil
}

func (s *Rooms) selectTimelineRevisions(ctx context.Context, tx *sql.Tx, cut historyCut, bounds timelineRange) (int64, int64, error) {
	var after, through sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
SELECT MIN(b.base_revision),MAX(b.last_revision) FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq<=$2 AND e.recorded_at BETWEEN $3 AND $4`,
		cut.state.Room.ID, cut.event, s.timestamp(bounds.left), s.timestamp(bounds.right)).Scan(&after, &through); err != nil {
		return 0, 0, fmt.Errorf("select timeline revision window: %w", err)
	}
	if after.Valid {
		return max(after.Int64, through.Int64-maxAnalyticsRevisions), through.Int64, nil
	}
	var previous int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(b.last_revision),0) FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq<=$2 AND e.recorded_at<$3`,
		cut.state.Room.ID, cut.event, s.timestamp(bounds.left)).Scan(&previous); err != nil {
		return 0, 0, fmt.Errorf("read size before timeline window: %w", err)
	}
	return previous, previous, nil
}

func timelineInitialSize(ctx context.Context, tx *sql.Tx, cut historyCut, after int64, revisions []revisionFact) (analytics.SizePoint, error) {
	if len(revisions) > 0 {
		return analytics.SizePoint{Revision: after, CharCount: revisions[0].fact.Before}, nil
	}
	text, err := revisionText(ctx, tx, cut, after)
	return analytics.SizePoint{Revision: after, CharCount: utf8.RuneCountInString(text)}, err
}

func timelineFacts(revisions []revisionFact, bounds timelineRange, before *analytics.SizePoint) []analytics.Fact {
	facts := make([]analytics.Fact, 0, len(revisions))
	for _, revision := range revisions {
		fact := revision.fact
		switch {
		case fact.At.Before(bounds.left):
			before.Revision, before.CharCount = fact.Revision, fact.After
		case !fact.At.After(bounds.right):
			facts = append(facts, fact)
		}
	}
	return facts
}
