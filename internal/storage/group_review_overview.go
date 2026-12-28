package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/analytics"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const (
	groupReviewShortWindow = 15 * time.Minute
	groupReviewRefresh     = 5 * time.Second
	groupReviewMaxBuckets  = 120
	groupReviewRateWindow  = 10 * time.Minute
)

type ReviewIntervalSummary struct {
	RatePerTenMinutes *float64 `json:"rate_per_10m"`
	Fraction          *float64 `json:"fraction"`
	Count             int      `json:"count"`
	DurationMS        int64    `json:"duration_ms"`
	MaxMS             int64    `json:"max_ms"`
	CurrentMS         int64    `json:"current_ms"`
	Incomplete        bool     `json:"incomplete"`
}

type GroupReviewRow struct {
	ID                string     `json:"room_id"`
	Title             string     `json:"title"`
	Alias             string     `json:"alias"`
	Status            string     `json:"status"`
	FirstJoinAt       *time.Time `json:"first_join_at"`
	DeadlineAt        *time.Time `json:"deadline_at"`
	ClosedAt          *time.Time `json:"closed_at"`
	LastStudentEditAt *time.Time `json:"last_student_edit_at"`
	ElapsedMS         *int64     `json:"elapsed_ms"`
	RemainingMS       *int64     `json:"remaining_ms"`
	EventSeq          int64      `json:"through_event_seq"`
	ReviewSeq         int64      `json:"through_review_seq"`
	GroupReviewFacts
	contextEnabled bool
	inactivity     time.Duration
	start, end     time.Time
}

type GroupReviewFacts struct {
	FactsEventSeq  int64                  `json:"facts_through_event_seq"`
	FactsReviewSeq int64                  `json:"facts_through_review_seq"`
	RunCount       int                    `json:"run_count_window"`
	Revisions      int64                  `json:"revision_count_window"`
	ContextQuality string                 `json:"context_quality"`
	Hidden         ReviewIntervalSummary  `json:"hidden"`
	Unfocused      ReviewIntervalSummary  `json:"unfocused"`
	OutsideFocus   ReviewIntervalSummary  `json:"outside_focus"`
	Disconnected   ReviewIntervalSummary  `json:"disconnected"`
	Edits          []analytics.EditBucket `json:"edits"`
}

type GroupReviewTotals struct {
	Rooms           int `json:"rooms"`
	Started         int `json:"started"`
	Active          int `json:"active"`
	Disconnected    int `json:"disconnected"`
	Closed          int `json:"closed"`
	ContextMeasured int `json:"context_measured"`
}

type GroupReviewOverview struct {
	AsOf      time.Time          `json:"as_of"`
	Group     RoomGroup          `json:"group"`
	Rights    GroupReviewSession `json:"rights"`
	Rows      []GroupReviewRow   `json:"rows"`
	Totals    GroupReviewTotals  `json:"totals"`
	RefreshMS int                `json:"refresh_ms"`
}

func (s *Rooms) ReviewGroupOverview(ctx context.Context, scope GroupReviewScope, window string) (GroupReviewOverview, error) {
	s.overviewMetrics.requests.Add(1)
	for {
		result, err := s.reviewGroupOverview(ctx, scope, window)
		retry, err := waitAnalytics(ctx, err)
		if !retry {
			return result, err
		}
	}
}

func (s *Rooms) reviewGroupOverview(ctx context.Context, scope GroupReviewScope, window string) (GroupReviewOverview, error) {
	var length time.Duration
	switch window {
	case "", "15m":
		length = groupReviewShortWindow
	case "60m":
		length = time.Hour
	case "all":
	default:
		return GroupReviewOverview{}, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	started := time.Now()
	rights, err := s.resolveGroupReview(ctx, tx, scope, now, false)
	s.observeOverviewSQL(started, 1)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	started = time.Now()
	group, err := s.readRoomGroup(ctx, tx, rights.GroupID, now)
	s.observeOverviewSQL(started, 1)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	group.Notes = ""
	result := GroupReviewOverview{AsOf: now, Group: group, Rights: rights, RefreshMS: int(groupReviewRefresh.Milliseconds()), Rows: []GroupReviewRow{}}
	if err := s.readGroupReviewRows(ctx, tx, &result, length); err != nil {
		return GroupReviewOverview{}, err
	}
	if err := s.cachedGroupReviewFacts(ctx, tx, &result, window); err != nil {
		return GroupReviewOverview{}, err
	}
	updateGroupReviewTotals(&result, now)
	return result, nil
}

func updateGroupReviewTotals(result *GroupReviewOverview, now time.Time) {
	for i := range result.Rows {
		row := &result.Rows[i]
		result.Totals.Rooms++
		if row.FirstJoinAt != nil {
			result.Totals.Started++
		}
		if row.Status == ManagedClosed {
			result.Totals.Closed++
		}
		if row.Status != ManagedClosed && row.LastStudentEditAt != nil {
			age := now.Sub(*row.LastStudentEditAt)
			if age <= 2*time.Minute {
				result.Totals.Active++
			}
			if age <= row.inactivity {
				row.Status = "editing"
			} else {
				row.Status = "idle"
			}
		}
		if row.Status != ManagedClosed && row.Disconnected.CurrentMS > 0 {
			result.Totals.Disconnected++
			row.Status = "connection_lost"
		} else if row.Status != ManagedClosed && row.Hidden.CurrentMS > 0 {
			row.Status = "page_hidden"
		}
		if row.ContextQuality == "complete" {
			result.Totals.ContextMeasured++
		}
	}
}

func (s *Rooms) readGroupReviewRows(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview, length time.Duration) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	query := `SELECT r.id,e.title,r.alias,r.status,r.interview_started_at,e.deadline_at,e.end_at,r.closed_at,e.begin_at,d.event_seq,r.review_seq,p.policy_json,(SELECT v.recorded_at FROM room_events v WHERE v.room_id=r.id AND v.event_type='edit.accepted' AND v.actor_role_at_event='participant' ORDER BY v.seq DESC LIMIT 1) FROM rooms r JOIN room_extensions e ON e.room_id=r.id JOIN document_heads d ON d.room_id=r.id JOIN room_settings p ON p.room_id=r.id WHERE e.group_id=$1 ORDER BY r.id`
	rows, err := tx.QueryContext(ctx, query, result.Group.ID)
	if err != nil {
		return fmt.Errorf("read group review rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		countRows++
		var row GroupReviewRow
		var joined, deadline, end, closed, begin, last *timestampValue
		var policyJSON []byte
		if err := rows.Scan(&row.ID, &row.Title, &row.Alias, &row.Status, &joined, &deadline, &end, &closed, &begin, &row.EventSeq, &row.ReviewSeq, &policyJSON, &last); err != nil {
			return fmt.Errorf("scan group review room: %w", err)
		}
		var policy settings.Policy
		if err := json.Unmarshal(policyJSON, &policy); err != nil {
			return fmt.Errorf("decode group review policy: %w", err)
		}
		row.contextEnabled = policy.ContextTrackingEnabled
		row.inactivity = policy.Analytics.WithTimelineDefaults().Inactivity
		row.FirstJoinAt, row.DeadlineAt, row.ClosedAt, row.LastStudentEditAt = classroomTime(joined), classroomTime(deadline), classroomTime(closed), classroomTime(last)
		initializeReviewRow(&row, joined, deadline, end, closed, begin, result.AsOf, length)
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate group review rooms: %w", err)
	}
	return nil
}

func initializeReviewRow(row *GroupReviewRow, joined, deadline, end, closed, begin *timestampValue, now time.Time, length time.Duration) {
	row.ContextQuality = "disabled"
	if row.contextEnabled {
		row.ContextQuality = "complete"
	}
	row.Edits = []analytics.EditBucket{}
	row.FactsEventSeq, row.FactsReviewSeq = row.EventSeq, row.ReviewSeq
	row.end = now
	if closed != nil && closed.Before(row.end) {
		row.end = closed.Time
	}
	if row.Status == ManagedClosed {
		row.RemainingMS = new(int64(0))
	} else {
		if joined == nil {
			row.Status = ManagedWaiting
			if begin != nil && begin.After(now) {
				row.Status = ManagedScheduled
			}
			deadline = end
		} else {
			row.Status = ManagedRunning
		}
		if deadline != nil {
			remaining := max(int64(0), deadline.Sub(now).Milliseconds())
			row.RemainingMS = &remaining
		}
	}
	if joined != nil {
		elapsed := max(int64(0), row.end.Sub(joined.Time).Milliseconds())
		row.ElapsedMS = &elapsed
		row.start = joined.Time
		if length > 0 && row.end.Add(-length).After(row.start) {
			row.start = row.end.Add(-length)
		}
		if row.end.After(row.start) {
			step := time.Minute
			if length == 0 {
				step = max(step, (row.end.Sub(row.start)+groupReviewMaxBuckets-1)/groupReviewMaxBuckets)
			}
			for at := row.start; at.Before(row.end); at = at.Add(step) {
				row.Edits = append(row.Edits, analytics.EditBucket{StartedAt: at, EndedAt: minTime(at.Add(step), row.end)})
			}
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type reviewInterval struct {
	start, end time.Time
	open       bool
	unknown    bool
}

func summarizeIntervals(intervals []reviewInterval, start, end time.Time) ReviewIntervalSummary {
	result := ReviewIntervalSummary{}
	valid := make([]reviewInterval, 0, len(intervals))
	for _, i := range intervals {
		if i.unknown {
			result.Incomplete = true
			if !i.start.IsZero() && !i.start.Before(start) && i.start.Before(end) {
				result.Count++
			}
			continue
		}
		if i.end.After(start) && i.start.Before(end) {
			valid = append(valid, i)
		}
	}
	slices.SortFunc(valid, func(a, b reviewInterval) int { return a.start.Compare(b.start) })
	merged := make([]reviewInterval, 0, len(valid))
	for _, i := range valid {
		if len(merged) > 0 && !i.start.After(merged[len(merged)-1].end) {
			last := &merged[len(merged)-1]
			if i.end.After(last.end) {
				last.end = i.end
			}
			last.open = last.open || i.open
			continue
		}
		merged = append(merged, i)
	}
	for _, i := range merged {
		if !i.start.Before(start) {
			result.Count++
		}
		clipped := i.start
		if clipped.Before(start) {
			clipped = start
		}
		duration := minTime(i.end, end).Sub(clipped).Milliseconds()
		result.DurationMS += duration
		result.MaxMS = max(result.MaxMS, duration)
		if i.open {
			result.CurrentMS = max(result.CurrentMS, duration)
		}
	}
	if width := end.Sub(start); width > 0 && !result.Incomplete {
		fraction := float64(result.DurationMS) * float64(time.Millisecond) / float64(width)
		result.Fraction = &fraction
		if width >= groupReviewRateWindow {
			rate := float64(result.Count) * float64(groupReviewRateWindow) / float64(width)
			result.RatePerTenMinutes = &rate
		}
	}
	return result
}

func (s *Rooms) readGroupReviewFacts(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview) error {
	byID := make(map[string]*GroupReviewRow, len(result.Rows))
	earliest := result.AsOf
	for i := range result.Rows {
		r := &result.Rows[i]
		byID[r.ID] = r
		if !r.start.IsZero() && r.start.Before(earliest) {
			earliest = r.start
		}
	}
	if err := s.readGroupEdits(ctx, tx, result.Group.ID, earliest, byID); err != nil {
		return err
	}
	if err := s.readGroupRuns(ctx, tx, result.Group.ID, earliest, byID); err != nil {
		return err
	}
	return s.readGroupIntervals(ctx, tx, result.Group.ID, earliest, byID)
}

func (s *Rooms) readGroupEdits(ctx context.Context, tx *sql.Tx, groupID string, earliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	// Batches retain exact code-point additions/removals and author role at acceptance.
	edits, err := tx.QueryContext(ctx, `SELECT b.room_id,v.recorded_at,b.last_revision-b.base_revision,b.added_chars,b.deleted_chars FROM edit_batches b JOIN room_events v ON v.room_id=b.room_id AND v.seq=b.event_seq JOIN room_extensions e ON e.room_id=b.room_id WHERE e.group_id=$1 AND v.recorded_at>=$2 AND v.actor_role_at_event='participant'`, groupID, s.timestamp(earliest))
	if err != nil {
		return fmt.Errorf("read group edit facts: %w", err)
	}
	defer func() { _ = edits.Close() }()
	for edits.Next() {
		countRows++
		var id string
		var at timestampValue
		var count int64
		var added, deleted int
		if err := edits.Scan(&id, &at, &count, &added, &deleted); err != nil {
			return fmt.Errorf("scan group edit facts: %w", err)
		}
		r := byID[id]
		if r == nil || r.start.IsZero() || at.Before(r.start) || !at.Before(r.end) {
			continue
		}
		r.Revisions += count
		for i := range r.Edits {
			b := &r.Edits[i]
			if !at.Before(b.StartedAt) && at.Before(b.EndedAt) {
				b.Added += added
				b.Deleted += deleted
				break
			}
		}
	}
	if err := edits.Err(); err != nil {
		return fmt.Errorf("iterate group edit facts: %w", err)
	}
	if err := edits.Close(); err != nil {
		return fmt.Errorf("close group edit facts: %w", err)
	}
	return nil
}

func (s *Rooms) readGroupRuns(ctx context.Context, tx *sql.Tx, groupID string, earliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	runs, err := tx.QueryContext(ctx, `SELECT x.room_id,x.started_at FROM execution_runs x JOIN room_extensions e ON e.room_id=x.room_id JOIN room_events v ON v.room_id=x.room_id AND v.seq=x.start_seq WHERE e.group_id=$1 AND x.started_at>=$2 AND v.actor_role_at_event='participant'`, groupID, s.timestamp(earliest))
	if err != nil {
		return fmt.Errorf("read group run facts: %w", err)
	}
	defer func() { _ = runs.Close() }()
	for runs.Next() {
		countRows++
		var id string
		var at timestampValue
		if err := runs.Scan(&id, &at); err != nil {
			return fmt.Errorf("scan group run facts: %w", err)
		}
		r := byID[id]
		if r != nil && !r.start.IsZero() && !at.Before(r.start) && at.Before(r.end) {
			r.RunCount++
		}
	}
	if err := runs.Err(); err != nil {
		return fmt.Errorf("iterate group run facts: %w", err)
	}
	if err := runs.Close(); err != nil {
		return fmt.Errorf("close group run facts: %w", err)
	}
	return nil
}

func (s *Rooms) readGroupIntervals(ctx context.Context, tx *sql.Tx, groupID string, earliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	intervals, err := tx.QueryContext(ctx, `SELECT i.room_id,i.kind,i.observed_at,i.started_at,i.ended_at,i.end_seq IS NOT NULL FROM review_intervals i JOIN room_extensions e ON e.room_id=i.room_id WHERE e.group_id=$1 AND (i.ended_at IS NULL OR i.ended_at>=$2)`, groupID, s.timestamp(earliest))
	if err != nil {
		return fmt.Errorf("read group context: %w", err)
	}
	defer func() { _ = intervals.Close() }()
	facts := map[string]map[string][]reviewInterval{}
	for intervals.Next() {
		countRows++
		var id, kind string
		var observed timestampValue
		var start, end *timestampValue
		var finished bool
		if err := intervals.Scan(&id, &kind, &observed, &start, &end, &finished); err != nil {
			return fmt.Errorf("scan group context: %w", err)
		}
		r := byID[id]
		if r == nil || r.start.IsZero() || !r.contextEnabled {
			continue
		}
		i, ok := normalizeGroupInterval(r, kind, observed, start, end, finished)
		if !ok {
			continue
		}
		if facts[id] == nil {
			facts[id] = map[string][]reviewInterval{}
		}
		facts[id][kind] = append(facts[id][kind], i)
	}
	if err := intervals.Err(); err != nil {
		return fmt.Errorf("iterate group context: %w", err)
	}
	for id, f := range facts {
		r := byID[id]
		r.Hidden = summarizeIntervals(f["page_hidden"], r.start, r.end)
		r.Unfocused = summarizeIntervals(f["window_unfocused"], r.start, r.end)
		r.Disconnected = summarizeIntervals(f["room_connection_lost"], r.start, r.end)
		r.OutsideFocus = summarizeIntervals(append(f["page_hidden"], f["window_unfocused"]...), r.start, r.end)
		if r.Hidden.Incomplete || r.Unfocused.Incomplete || r.Disconnected.Incomplete {
			r.ContextQuality = "incomplete"
		}
	}
	return nil
}

func normalizeGroupInterval(r *GroupReviewRow, kind string, observed timestampValue, start, end *timestampValue, finished bool) (reviewInterval, bool) {
	i := reviewInterval{end: r.end, open: !finished && r.ClosedAt == nil, unknown: start == nil || (finished && end == nil)}
	if start != nil {
		i.start = start.Time
	}
	if end != nil {
		i.end = end.Time
	}
	if kind == "room_connection_lost" {
		if start == nil {
			i.start = observed.Time
			i.unknown = finished && end == nil
		}
		if i.end.Sub(i.start) < connectionGap {
			return reviewInterval{}, false
		}
	}
	return i, true
}

// Only numeric facts are retained. The membership key is rebuilt from the fresh
// authorized snapshot on every call, along with current metadata and timers.
type cachedGroupReview struct {
	AsOf  time.Time
	Facts map[string]GroupReviewFacts
}

func (s *Rooms) cachedGroupReviewFacts(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview, window string) error {
	cache := s.analyticsCache
	if cache == nil || !cache.stats.Config.Enabled || cache.stats.Config.OverviewTTL == 0 {
		return s.readGroupReviewFacts(ctx, tx, result)
	}
	var key strings.Builder
	key.WriteString("group:" + result.Group.ID + ":" + window)
	for _, row := range result.Rows {
		key.WriteString(":" + row.ID)
		if row.FirstJoinAt != nil {
			key.WriteString(row.FirstJoinAt.Format(time.RFC3339Nano))
		}
		if row.ClosedAt != nil {
			key.WriteString(row.ClosedAt.Format(time.RFC3339Nano))
		}
		if row.contextEnabled {
			key.WriteString("+context")
		}
	}
	digest := sha256.Sum256([]byte(key.String()))
	cacheKey := "group:" + hex.EncodeToString(digest[:])
	var cached cachedGroupReview
	if cache.get(cacheKey, result.AsOf, &cached) {
		result.AsOf = cached.AsOf
		for i := range result.Rows {
			row := &result.Rows[i]
			row.GroupReviewFacts = cached.Facts[row.ID]
		}
		return nil
	}
	finish, err := cache.claim(cacheKey)
	if err != nil {
		return err
	}
	defer finish()
	if err := s.readGroupReviewFacts(ctx, tx, result); err != nil {
		return err
	}
	cached = cachedGroupReview{AsOf: result.AsOf, Facts: make(map[string]GroupReviewFacts, len(result.Rows))}
	for _, row := range result.Rows {
		cached.Facts[row.ID] = row.GroupReviewFacts
	}
	cache.put(cacheKey, result.AsOf, cache.stats.Config.OverviewTTL, cached)
	return nil
}
