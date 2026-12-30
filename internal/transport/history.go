package transport

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/gin-gonic/gin"
)

const maxTimelinePoints = 500

func (h *roomHTTP) historyView(view history.View) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := h.editActor(c, false)
		if !ok {
			return
		}
		query, err := parseHistoryQuery(c, view)
		if err != nil {
			roomError(c, err)
			return
		}
		result, err := h.service.ReviewHistory(c.Request.Context(), actor, query)
		if err != nil {
			roomError(c, err)
			return
		}
		writeRoomJSON(c, http.StatusOK, result)
	}
}

func parseHistoryQuery(c *gin.Context, view history.View) (history.Query, error) {
	q := history.Query{View: view, Limit: defaultSyncPage, MaxPoints: maxTimelinePoints}
	var err error
	q.Through, err = optionalHistoryNumber(c, "through_event_seq")
	if err != nil {
		return q, err
	}
	switch view {
	case history.EventsView:
		err = parseHistoryPage(c, "after_event_seq", &q)
	case history.GroupsView, history.RevisionsView:
		err = parseHistoryPage(c, "after_revision", &q)
	case history.RevisionView:
		q.Revision, err = parseHistoryNumber(c.Param("revision"))
		if err == nil {
			q.AtEvent, err = optionalHistoryNumber(c, "at_event_seq")
		}
	case history.DiffView:
		q.FromRevision, err = parseHistoryNumber(c.Query("from_revision"))
		if err == nil {
			q.Revision, err = parseHistoryNumber(c.Query("to_revision"))
		}
	case history.AnalyticsView:
		err = parseAnalyticsQuery(c, &q)
	case history.FeedView:
		err = parseFeedQuery(c, &q)
	case history.ReviewDataView:
		q.ThroughReview, err = optionalHistoryNumber(c, "through_review_seq")
	case history.ReviewListView:
		err = parseReviewListQuery(c, &q)
	}
	return q, err
}

func parseReviewListQuery(c *gin.Context, q *history.Query) error {
	if err := parseHistoryPage(c, "after_item", q); err != nil {
		return err
	}
	var err error
	q.ThroughReview, err = optionalHistoryNumber(c, "through_review_seq")
	if err != nil {
		return err
	}
	if err := parseReviewAnchor(c, q); err != nil {
		return err
	}
	q.Detail = c.DefaultQuery("detail", "episodes")
	switch q.Detail {
	case "episodes", "groups", "revisions":
	default:
		return collaboration.ErrInvalidRequest
	}
	q.Start, err = historyTime(c, "start_at")
	if err != nil {
		return err
	}
	q.End, err = historyTime(c, "end_at")
	if err != nil {
		return err
	}
	if q.Start != nil && q.End != nil && q.Start.After(*q.End) {
		return collaboration.ErrInvalidRequest
	}
	switch c.Query("compact_runs") {
	case boolTrue:
		q.CompactRuns = true
	case "", "false":
	default:
		return collaboration.ErrInvalidRequest
	}
	q.Filter, q.Author = c.Query("kind"), c.Query("author")
	switch q.Filter {
	case "", "run", "edit", "note", "note_change", history.ReviewFilterNotes, "context":
		return nil
	default:
		return collaboration.ErrInvalidRequest
	}
}

func parseReviewAnchor(c *gin.Context, q *history.Query) error {
	q.AnchorItem = c.Query("anchor_item")
	switch c.Query("list_version") {
	case boolTrue:
		q.ListVersion = true
	case "", "false":
	default:
		return collaboration.ErrInvalidRequest
	}
	if (q.After != 0 || q.AnchorItem != "") && (q.Through == nil || q.ThroughReview == nil) {
		return collaboration.ErrInvalidCursor
	}
	if len(q.AnchorItem) > 128 || (q.After != 0 && q.AnchorItem != "") {
		return collaboration.ErrInvalidCursor
	}
	return nil
}

func parseFeedQuery(c *gin.Context, q *history.Query) error {
	if err := parseHistoryPage(c, "after_revision", q); err != nil {
		return err
	}
	afterSeq, err := optionalHistoryNumber(c, "after_event_seq")
	if err != nil {
		return err
	}
	if afterSeq != nil {
		q.AfterEvent = *afterSeq
	}
	switch c.Query("kind") {
	case "run":
		q.RunsOnly = true
	case "":
	default:
		return collaboration.ErrInvalidRequest
	}
	return nil
}

func parseHistoryPage(c *gin.Context, key string, q *history.Query) error {
	after, err := optionalHistoryNumber(c, key)
	if err != nil {
		return err
	}
	if after != nil {
		q.After = *after
	}
	limit, err := optionalHistoryNumber(c, "limit")
	if err != nil {
		return err
	}
	if limit != nil {
		if *limit < 1 || *limit > collaboration.MaxSyncPage {
			return collaboration.ErrInvalidCursor
		}
		q.Limit = int(*limit)
	}
	return nil
}

func parseAnalyticsQuery(c *gin.Context, q *history.Query) error {
	limit, err := optionalHistoryNumber(c, "max_points")
	if err != nil {
		return err
	}
	if limit != nil {
		if *limit < 1 || *limit > maxTimelinePoints {
			return collaboration.ErrInvalidCursor
		}
		q.MaxPoints = int(*limit)
	}
	q.Start, err = historyTime(c, "start_at")
	if err != nil {
		return err
	}
	q.End, err = historyTime(c, "end_at")
	if err != nil {
		return err
	}
	if q.Start != nil && q.End != nil && q.Start.After(*q.End) {
		return collaboration.ErrInvalidCursor
	}
	return nil
}

func historyTime(c *gin.Context, key string) (*time.Time, error) {
	raw, ok := c.GetQuery(key)
	if !ok {
		return nil, nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, collaboration.ErrInvalidCursor)
	}
	utc := value.UTC()
	return &utc, nil
}

func optionalHistoryNumber(c *gin.Context, key string) (*int64, error) {
	raw, present := c.GetQuery(key)
	if !present {
		return nil, nil
	}
	n, err := parseHistoryNumber(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return &n, nil
}

func parseHistoryNumber(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > collaboration.MaxSequence {
		return 0, collaboration.ErrInvalidCursor
	}
	return n, nil
}
