package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/analytics"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const (
	groupReviewShortWindow     = 15 * time.Minute
	groupReviewDefaultWindow   = "15m"
	groupReviewContextComplete = "complete"
	groupReviewRefresh         = 5 * time.Second
	groupReviewMaxBuckets      = 120
	groupReviewRateWindow      = 10 * time.Minute
	reviewContextUnavailable   = "unavailable"
	reviewScopeRoomSQL         = " AND e.room_id=$3"
	reviewFactRoomJoinSQL      = " JOIN rooms r ON r.id=e.room_id"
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
	ID                         string     `json:"room_id"`
	Title                      string     `json:"title"`
	Notes                      string     `json:"notes"`
	Alias                      string     `json:"alias"`
	Status                     string     `json:"status"`
	AdmissionLocked            bool       `json:"admission_locked"`
	ExecutionEnabled           bool       `json:"execution_enabled"`
	ExecutionAvailable         bool       `json:"execution_available"`
	ReviewerCanToggleExecution bool       `json:"reviewer_can_toggle_execution"`
	FirstJoinAt                *time.Time `json:"first_join_at"`
	DeadlineAt                 *time.Time `json:"deadline_at"`
	ClosedAt                   *time.Time `json:"closed_at"`
	LastStudentEditAt          *time.Time `json:"last_student_edit_at"`
	ElapsedMS                  *int64     `json:"elapsed_ms"`
	RemainingMS                *int64     `json:"remaining_ms"`
	EventSeq                   int64      `json:"through_event_seq"`
	ReviewSeq                  int64      `json:"through_review_seq"`
	GroupReviewFacts
	contextEnabled bool
	inactivity     time.Duration
	start, end     time.Time
}

type GroupReviewEditBucket struct {
	analytics.EditBucket
	Runs         int  `json:"runs,omitempty"`
	Hidden       bool `json:"hidden,omitempty"`
	Unfocused    bool `json:"unfocused,omitempty"`
	Disconnected bool `json:"disconnected,omitempty"`
}

type GroupReviewFacts struct {
	FactsEventSeq  int64                   `json:"facts_through_event_seq"`
	FactsReviewSeq int64                   `json:"facts_through_review_seq"`
	RunCount       int                     `json:"run_count_window"`
	Revisions      int64                   `json:"revision_count_window"`
	ContextQuality string                  `json:"context_quality"`
	Hidden         ReviewIntervalSummary   `json:"hidden"`
	Unfocused      ReviewIntervalSummary   `json:"unfocused"`
	OutsideFocus   ReviewIntervalSummary   `json:"outside_focus"`
	Disconnected   ReviewIntervalSummary   `json:"disconnected"`
	Edits          []GroupReviewEditBucket `json:"edits"`
}

type GroupReviewContextAggregate struct {
	Rooms            int      `json:"rooms"`
	Measured         int      `json:"measured"`
	Fraction         *float64 `json:"fraction"`
	MedianDurationMS *float64 `json:"median_duration_ms"`
}

type GroupReviewContextTotals struct {
	Hidden       GroupReviewContextAggregate `json:"hidden"`
	Unfocused    GroupReviewContextAggregate `json:"unfocused"`
	OutsideFocus GroupReviewContextAggregate `json:"outside_focus"`
	Disconnected GroupReviewContextAggregate `json:"disconnected"`
}

type GroupReviewTotals struct {
	Rooms           int                      `json:"rooms"`
	Started         int                      `json:"started"`
	Active          int                      `json:"active"`
	Disconnected    int                      `json:"disconnected"`
	Closed          int                      `json:"closed"`
	ContextMeasured int                      `json:"context_measured"`
	Context         GroupReviewContextTotals `json:"context"`
}

type GroupReviewOverview struct {
	AsOf       time.Time                `json:"as_of"`
	ServerNow  time.Time                `json:"server_now"`
	Actions    GroupReviewActionSummary `json:"actions"`
	Order      *string                  `json:"order"`
	NewMatches int                      `json:"new_matches"`
	PageStart  int                      `json:"page_start"`
	roomID     string
	Group      RoomGroup          `json:"group"`
	Rights     GroupReviewSession `json:"rights"`
	Rows       []GroupReviewRow   `json:"rows"`
	Totals     GroupReviewTotals  `json:"totals"`
	RefreshMS  int                `json:"refresh_ms"`
	Matched    int                `json:"matched"`
	NextCursor *string            `json:"next_cursor"`
}

func (s *Rooms) ReviewGroupOverview(ctx context.Context, scope GroupReviewScope, window string) (GroupReviewOverview, error) {
	s.overviewMetrics.requests.Add(1)
	for {
		result, err := s.reviewGroupOverview(ctx, scope, window)
		retry, err := waitAnalytics(ctx, err)
		if !retry {
			result.ServerNow = s.now().UTC()
			return result, err
		}
	}
}

func (s *Rooms) reviewGroupOverview(ctx context.Context, scope GroupReviewScope, window string) (GroupReviewOverview, error) {
	length, err := reviewWindowLength(window)
	if err != nil {
		return GroupReviewOverview{}, err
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
	lookup, err := s.startGroupReviewCache(rights.GroupID, window, now)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	defer lookup.close()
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
	if err := s.cachedGroupReviewFacts(ctx, tx, &result, &lookup); err != nil {
		return GroupReviewOverview{}, err
	}
	updateGroupReviewTotals(&result, now)
	result.Actions = summarizeGroupReviewActions(result.Rows, rights.LinkID == "")
	result.Matched = len(result.Rows)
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
			row.Status = reviewPageHidden
		}
		if row.ContextQuality == groupReviewContextComplete && row.Hidden.Fraction != nil {
			result.Totals.ContextMeasured++
		}
	}
	result.Totals.Context = GroupReviewContextTotals{
		Hidden:       reviewContextAggregate(result.Rows, func(r GroupReviewRow) ReviewIntervalSummary { return r.Hidden }),
		Unfocused:    reviewContextAggregate(result.Rows, func(r GroupReviewRow) ReviewIntervalSummary { return r.Unfocused }),
		OutsideFocus: reviewContextAggregate(result.Rows, func(r GroupReviewRow) ReviewIntervalSummary { return r.OutsideFocus }),
		Disconnected: reviewContextAggregate(result.Rows, func(r GroupReviewRow) ReviewIntervalSummary { return r.Disconnected }),
	}
}

func reviewContextAggregate(rows []GroupReviewRow, selectSummary func(GroupReviewRow) ReviewIntervalSummary) GroupReviewContextAggregate {
	var result GroupReviewContextAggregate
	var durations []int64
	for _, row := range rows {
		if row.ContextQuality != groupReviewContextComplete {
			continue
		}
		summary := selectSummary(row)
		if summary.Fraction == nil {
			continue
		}
		durations = append(durations, summary.DurationMS)
		if summary.Count > 0 || summary.DurationMS > 0 {
			result.Rooms++
		}
	}
	result.Measured = len(durations)
	if result.Measured > 0 {
		slices.Sort(durations)
		result.Fraction = new(float64(result.Rooms) / float64(result.Measured))
		const middleValues = 2
		median := (float64(durations[(result.Measured-1)/middleValues]) + float64(durations[result.Measured/middleValues])) / middleValues
		result.MedianDurationMS = &median
	}
	return result
}

func (s *Rooms) readGroupReviewRows(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview, length time.Duration) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	query := `SELECT r.id,e.title,e.notes,r.alias,r.status,r.interview_started_at,e.deadline_at,e.end_at,r.closed_at,e.begin_at,d.event_seq,r.review_seq,r.admission_locked,COALESCE(x.enabled,FALSE),p.policy_json,(SELECT v.recorded_at FROM room_events v WHERE v.room_id=r.id AND v.event_type='edit.accepted' AND v.actor_role_at_event='participant' ORDER BY v.seq DESC LIMIT 1) FROM rooms r JOIN room_extensions e ON e.room_id=r.id JOIN document_heads d ON d.room_id=r.id JOIN room_settings p ON p.room_id=r.id LEFT JOIN room_execution x ON x.room_id=r.id WHERE e.group_id=$1`
	args := []any{result.Group.ID}
	if result.roomID != "" {
		query += " AND r.id=$2"
		args = append(args, result.roomID)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY r.id", args...)
	if err != nil {
		return fmt.Errorf("read group review rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		countRows++
		var row GroupReviewRow
		var joined, deadline, end, closed, begin, last *timestampValue
		var policyJSON []byte
		if err := rows.Scan(&row.ID, &row.Title, &row.Notes, &row.Alias, &row.Status, &joined, &deadline, &end, &closed, &begin, &row.EventSeq, &row.ReviewSeq, &row.AdmissionLocked, &row.ExecutionEnabled, &policyJSON, &last); err != nil {
			return fmt.Errorf("scan group review room: %w", err)
		}
		var policy settings.Policy
		if err := json.Unmarshal(policyJSON, &policy); err != nil {
			return fmt.Errorf("decode group review policy: %w", err)
		}
		row.ExecutionAvailable = policy.CodeExecution != nil && len(policy.CodeExecution.AllowedLanguages) > 0
		row.ReviewerCanToggleExecution = row.ExecutionAvailable && policy.CodeExecution.ReviewerCanToggle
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
		row.ContextQuality = reviewContextUnavailable
		if joined != nil {
			row.ContextQuality = groupReviewContextComplete
		}
	}
	row.Edits = []GroupReviewEditBucket{}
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
				var bucket GroupReviewEditBucket
				bucket.StartedAt = at
				bucket.EndedAt = minTime(at.Add(step), row.end)
				row.Edits = append(row.Edits, bucket)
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

// A known bound can exclude the episode even when its other bound is missing.
func (i reviewInterval) couldOverlap(start, end time.Time) bool {
	return (i.end.IsZero() || i.end.After(start)) && (i.start.IsZero() || i.start.Before(end))
}

func summarizeIntervals(intervals []reviewInterval, start, end time.Time) ReviewIntervalSummary {
	result := ReviewIntervalSummary{}
	valid := make([]reviewInterval, 0, len(intervals))
	for _, i := range intervals {
		if i.unknown {
			// Only potential overlap makes this window incomplete.
			if !i.couldOverlap(start, end) {
				continue
			}
			result.Incomplete = true
			if !i.start.IsZero() && !i.start.Before(start) && i.start.Before(end) {
				result.Count++
			}
			continue
		}
		// A positive interval touching the left edge may connect to an
		// episode within the window. Keep it until after the union.
		if i.end.After(i.start) && !i.end.Before(start) && i.start.Before(end) {
			valid = append(valid, i)
		}
	}
	for _, i := range mergeReviewIntervals(valid) {
		if !i.end.After(start) {
			continue
		}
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

func mergeReviewIntervals(valid []reviewInterval) []reviewInterval {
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
	return merged
}

func (s *Rooms) readGroupReviewFacts(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview) error {
	byID := make(map[string]*GroupReviewRow, len(result.Rows))
	earliest := result.AsOf
	var activeEarliest time.Time
	for i := range result.Rows {
		r := &result.Rows[i]
		byID[r.ID] = r
		if r.start.IsZero() {
			continue
		}
		earliest = minTime(earliest, r.start)
		if r.ClosedAt == nil && (activeEarliest.IsZero() || r.start.Before(activeEarliest)) {
			activeEarliest = r.start
		}
	}
	if err := s.readGroupEdits(ctx, tx, result.Group.ID, result.roomID, earliest, activeEarliest, byID); err != nil {
		return err
	}
	if err := s.readGroupRuns(ctx, tx, result.Group.ID, result.roomID, earliest, activeEarliest, byID); err != nil {
		return err
	}
	return s.readGroupIntervals(ctx, tx, result.Group.ID, result.roomID, earliest, activeEarliest, byID)
}

func (s *Rooms) readGroupEdits(ctx context.Context, tx *sql.Tx, groupID, roomID string, earliest, activeEarliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	// Batches retain exact code-point additions/removals and author role at acceptance.
	query := `SELECT b.room_id,v.recorded_at,b.last_revision-b.base_revision,b.added_chars,b.deleted_chars FROM edit_batches b JOIN room_events v ON v.room_id=b.room_id AND v.seq=b.event_seq JOIN room_extensions e ON e.room_id=b.room_id`
	boundActive := roomID == "" && activeEarliest.After(earliest)
	if boundActive {
		query += reviewFactRoomJoinSQL
	}
	query += ` WHERE e.group_id=$1 AND v.recorded_at>=$2 AND v.actor_role_at_event='participant'`
	args := []any{groupID, s.timestamp(earliest)}
	if roomID != "" {
		query += reviewScopeRoomSQL
		args = append(args, roomID)
	} else if boundActive {
		query += " AND (r.closed_at IS NOT NULL OR v.recorded_at>=$3)"
		args = append(args, s.timestamp(activeEarliest))
	}
	edits, err := tx.QueryContext(ctx, query, args...)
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
		if b := reviewBucketAt(r.Edits, at.Time); b != nil {
			b.Added += added
			b.Deleted += deleted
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

func (s *Rooms) readGroupRuns(ctx context.Context, tx *sql.Tx, groupID, roomID string, earliest, activeEarliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	query := `SELECT x.room_id,x.started_at FROM execution_runs x JOIN room_extensions e ON e.room_id=x.room_id JOIN room_events v ON v.room_id=x.room_id AND v.seq=x.start_seq`
	boundActive := roomID == "" && activeEarliest.After(earliest)
	if boundActive {
		query += reviewFactRoomJoinSQL
	}
	query += ` WHERE e.group_id=$1 AND x.started_at>=$2 AND v.actor_role_at_event='participant'`
	args := []any{groupID, s.timestamp(earliest)}
	if roomID != "" {
		query += reviewScopeRoomSQL
		args = append(args, roomID)
	} else if boundActive {
		query += " AND (r.closed_at IS NOT NULL OR x.started_at>=$3)"
		args = append(args, s.timestamp(activeEarliest))
	}
	runs, err := tx.QueryContext(ctx, query, args...)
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
			if b := reviewBucketAt(r.Edits, at.Time); b != nil {
				b.Runs++
			}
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

func (s *Rooms) readGroupIntervals(ctx context.Context, tx *sql.Tx, groupID, roomID string, earliest, activeEarliest time.Time, byID map[string]*GroupReviewRow) error {
	started := time.Now()
	var countRows uint64
	defer func() { s.observeOverviewSQL(started, countRows) }()
	query := `SELECT i.room_id,i.kind,i.observed_at,i.started_at,` + contextIntervalEndCurrentSQL + `,i.end_seq IS NOT NULL FROM review_intervals i JOIN room_extensions e ON e.room_id=i.room_id JOIN rooms r ON r.id=i.room_id WHERE e.group_id=$1 AND (i.ended_at IS NULL OR i.ended_at>=$2)`
	args := []any{groupID, s.timestamp(earliest)}
	if roomID != "" {
		query += reviewScopeRoomSQL
		args = append(args, roomID)
	} else if activeEarliest.After(earliest) {
		// Keep unknown legacy/open ends and intervals touching the left edge
		// so unions preserve their onset. A known past end excludes even
		// an episode with unknown start.
		query += " AND (r.closed_at IS NOT NULL OR i.ended_at IS NULL OR i.ended_at>=$3)"
		args = append(args, s.timestamp(activeEarliest))
	}
	intervals, err := tx.QueryContext(ctx, query, args...)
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
	for id, r := range byID {
		if !r.contextEnabled || r.start.IsZero() {
			continue
		}
		f := facts[id]
		r.Hidden = summarizeIntervals(f["page_hidden"], r.start, r.end)
		r.Unfocused = summarizeIntervals(f["window_unfocused"], r.start, r.end)
		r.Disconnected = summarizeIntervals(f["room_connection_lost"], r.start, r.end)
		r.OutsideFocus = summarizeIntervals(append(f["page_hidden"], f["window_unfocused"]...), r.start, r.end)
		markReviewContext(r.Edits, f["page_hidden"], func(bucket *GroupReviewEditBucket) { bucket.Hidden = true })
		markReviewContext(r.Edits, f["window_unfocused"], func(bucket *GroupReviewEditBucket) { bucket.Unfocused = true })
		markReviewContext(r.Edits, f["room_connection_lost"], func(bucket *GroupReviewEditBucket) { bucket.Disconnected = true })
		if r.Hidden.Incomplete || r.Unfocused.Incomplete || r.Disconnected.Incomplete {
			r.ContextQuality = "incomplete"
		}
	}
	return nil
}

func reviewBucketAt(buckets []GroupReviewEditBucket, at time.Time) *GroupReviewEditBucket {
	index := sort.Search(len(buckets), func(i int) bool { return buckets[i].EndedAt.After(at) })
	if index == len(buckets) || at.Before(buckets[index].StartedAt) {
		return nil
	}
	return &buckets[index]
}

// Mark occupied buckets without expanding each interval over every bucket.
// Occupancy is deliberately separate from exact interval duration summaries.
func markReviewContext(buckets []GroupReviewEditBucket, intervals []reviewInterval, mark func(*GroupReviewEditBucket)) {
	if len(buckets) == 0 || len(intervals) == 0 {
		return
	}
	delta := make([]int, len(buckets)+1)
	for _, interval := range intervals {
		if interval.unknown || !interval.end.After(interval.start) {
			continue
		}
		first := sort.Search(len(buckets), func(i int) bool { return buckets[i].EndedAt.After(interval.start) })
		last := sort.Search(len(buckets), func(i int) bool { return !buckets[i].StartedAt.Before(interval.end) })
		if first < last {
			delta[first]++
			delta[last]--
		}
	}
	active := 0
	for i := range buckets {
		active += delta[i]
		if active > 0 {
			mark(&buckets[i])
		}
	}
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

// Only numeric facts are retained. The stable group/window key allows cold
// followers to wait after authorization, before reading all room metadata.
// A fresh membership fingerprint still gates use of the cached facts.
type cachedGroupReview struct {
	AsOf       time.Time
	Membership [sha256.Size]byte
	Facts      map[string]GroupReviewFacts
}

type groupReviewCacheLookup struct {
	cache   *analyticsCache
	key     string
	value   *cachedGroupReview
	release func()
}

func (s *Rooms) startGroupReviewCache(groupID, window string, now time.Time) (groupReviewCacheLookup, error) {
	cache := s.analyticsCache
	if cache == nil || !cache.stats.Config.Enabled || cache.stats.Config.OverviewTTL == 0 {
		return groupReviewCacheLookup{}, nil
	}
	if window == "" {
		window = groupReviewDefaultWindow
	}
	key := "group:" + groupID + ":" + window
	lookup := groupReviewCacheLookup{cache: cache, key: key}
	var value cachedGroupReview
	if cache.get(key, now, &value) {
		lookup.value = &value
		return lookup, nil
	}
	var err error
	lookup.release, err = cache.claim(key)
	return lookup, err
}

func (l *groupReviewCacheLookup) close() {
	if l.release != nil {
		l.release()
	}
}

func groupReviewMembership(rows []GroupReviewRow) [sha256.Size]byte {
	var key strings.Builder
	for _, row := range rows {
		key.WriteString(":" + row.ID)
		if row.FirstJoinAt != nil {
			key.WriteString("+joined:" + row.FirstJoinAt.Format(time.RFC3339Nano))
		}
		if row.ClosedAt != nil {
			key.WriteString("+closed:" + row.ClosedAt.Format(time.RFC3339Nano))
		}
		if row.contextEnabled {
			key.WriteString("+context")
		}
	}
	return sha256.Sum256([]byte(key.String()))
}

func (s *Rooms) cachedGroupReviewFacts(ctx context.Context, tx *sql.Tx, result *GroupReviewOverview, lookup *groupReviewCacheLookup) error {
	if lookup.cache == nil {
		return s.readGroupReviewFacts(ctx, tx, result)
	}
	membership := groupReviewMembership(result.Rows)
	if cached := lookup.value; cached != nil {
		if cached.Membership == membership {
			if cached.AsOf.After(result.AsOf) || slices.ContainsFunc(result.Rows, func(row GroupReviewRow) bool {
				facts := cached.Facts[row.ID]
				return facts.FactsEventSeq > row.EventSeq || facts.FactsReviewSeq > row.ReviewSeq
			}) {
				// A later snapshot may have finished first. Use this transaction's
				// own facts without replacing the newer cached entry.
				return s.readGroupReviewFacts(ctx, tx, result)
			}
			result.AsOf = cached.AsOf
			for i := range result.Rows {
				row := &result.Rows[i]
				row.GroupReviewFacts = cached.Facts[row.ID]
			}
			return nil
		}
		// Membership, first admission, closure or recording policy changed.
		// Remove only the candidate read by this request, and let followers
		// reauthorize from a new transaction if another builder won the race.
		lookup.cache.discard(lookup.key, cached.AsOf)
		var err error
		lookup.release, err = lookup.cache.claim(lookup.key)
		if err != nil {
			return err
		}
	}
	if err := s.readGroupReviewFacts(ctx, tx, result); err != nil {
		return err
	}
	cached := cachedGroupReview{AsOf: result.AsOf, Membership: membership, Facts: make(map[string]GroupReviewFacts, len(result.Rows))}
	for _, row := range result.Rows {
		cached.Facts[row.ID] = row.GroupReviewFacts
	}
	lookup.cache.put(lookup.key, result.AsOf, lookup.cache.stats.Config.OverviewTTL, cached)
	return nil
}
