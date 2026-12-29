package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const (
	reviewOrderTTL       = 4 * time.Hour
	reviewOrdersPerGroup = 128
	reviewOrderMaxSlots  = 20000
)

type reviewOrder struct {
	ids          []string
	initialCount int
}

// ReviewGroupPage creates or resumes a durable order. IDs are the only room
// data persisted. Values and rights always come from a freshly authorized cut.
func (s *Rooms) ReviewGroupPage(ctx context.Context, scope GroupReviewScope, page GroupReviewPage) (GroupReviewOverview, error) {
	if err := page.normalize(); err != nil {
		return GroupReviewOverview{}, err
	}
	if page.Limit == 0 {
		return GroupReviewOverview{}, collaboration.ErrInvalidRequest
	}
	offset, err := reviewOrderOffset(&page)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	overview, err := s.ReviewGroupOverview(ctx, scope, page.Window)
	if err != nil {
		return GroupReviewOverview{}, err
	}
	matches := slices.DeleteFunc(overview.Rows, func(r GroupReviewRow) bool {
		return !strings.Contains(strings.ToLower(r.Title+" "+r.Alias), page.Search) || !reviewMatchesFilter(r, page.Filter)
	})
	slices.SortFunc(matches, func(a, b GroupReviewRow) int { return compareReviewRows(a, b, page.Sort, page.Direction) })
	overview.Matched = len(matches)
	binding := reviewOrderBinding(overview.Rights, page)
	if page.Order == "" {
		page.Order = newUUID(s.now().UTC())
		if err := s.createReviewOrder(ctx, scope, page.Order, binding, &overview, matches); err != nil {
			return GroupReviewOverview{}, err
		}
		overview.NewMatches = 0
		overview.Rows = matches[:min(page.Limit, len(matches))]
		if len(matches) > page.Limit {
			overview.NextCursor = new(reviewOrderCursor(page.Order, page.Limit))
		}
	} else {
		order, err := s.resumeReviewOrder(ctx, scope, page.Order, binding, &overview, matches)
		if err != nil {
			return GroupReviewOverview{}, err
		}
		if offset > len(order.ids) {
			return GroupReviewOverview{}, collaboration.ErrInvalidCursor
		}
		overview.Rows = order.page(matches, offset, page.Limit, &overview, page.Order)
	}
	overview.Order = &page.Order
	overview.ServerNow = s.now().UTC()
	return overview, nil
}

func reviewOrderBinding(rights GroupReviewSession, page GroupReviewPage) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{rights.ID, rights.GroupID, page.Window, page.Sort, page.Direction, page.Search, page.Filter, strconv.Itoa(page.Limit)}, "\x00")))
	return hex.EncodeToString(digest[:])
}

func reviewOrderCursor(order string, offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(order + ":" + strconv.Itoa(offset)))
}

func reviewOrderOffset(page *GroupReviewPage) (int, error) {
	if page.Order != "" && !validID(page.Order) {
		return 0, collaboration.ErrInvalidCursor
	}
	if page.Cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(page.Cursor)
	id, number, ok := strings.Cut(string(raw), ":")
	offset, parseErr := strconv.Atoi(number)
	if err != nil || !ok || parseErr != nil || !validID(id) || offset < 1 || offset > reviewOrderMaxSlots || offset%page.Limit != 0 || (page.Order != "" && page.Order != id) {
		return 0, collaboration.ErrInvalidCursor
	}
	page.Order = id
	return offset, nil
}

func (s *Rooms) createReviewOrder(ctx context.Context, scope GroupReviewScope, id, binding string, overview *GroupReviewOverview, matches []GroupReviewRow) error {
	if len(matches) > reviewOrderMaxSlots {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC()
	started := time.Now()
	err = s.lockManagedGroup(ctx, tx, overview.Group.ID, now)
	s.observeOverviewSQL(started, 1)
	if err != nil {
		return err
	}
	now = s.now().UTC()
	if err := s.authorizeReviewOrder(ctx, tx, scope, now, true); err != nil {
		return err
	}
	started = time.Now()
	_, err = tx.ExecContext(ctx, `DELETE FROM group_review_orders WHERE group_id=$1 AND (expires_at<=$2 OR id IN (SELECT id FROM group_review_orders WHERE group_id=$1 ORDER BY expires_at DESC,id DESC LIMIT 2147483647 OFFSET $3))`, overview.Group.ID, s.timestamp(now), reviewOrdersPerGroup-1)
	s.observeOverviewSQL(started, 0)
	if err != nil {
		return fmt.Errorf("bound review orders: %w", err)
	}
	ids := make([]string, len(matches))
	for i, r := range matches {
		ids[i] = r.ID
	}
	encoded, _ := json.Marshal(ids)
	started = time.Now()
	_, err = tx.ExecContext(ctx, `INSERT INTO group_review_orders(id,group_id,binding,expires_at,initial_count,room_ids) VALUES($1,$2,$3,$4,$5,$6)`, id, overview.Group.ID, binding, s.timestamp(now.Add(reviewOrderTTL)), len(ids), string(encoded))
	s.observeOverviewSQL(started, 0)
	if err != nil {
		return fmt.Errorf("create review order: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit review order: %w", err)
	}
	return nil
}

func (s *Rooms) loadReviewOrder(ctx context.Context, tx *sql.Tx, id, binding, groupID string, now time.Time, write bool) (reviewOrder, error) {
	query := `SELECT room_ids,initial_count FROM group_review_orders WHERE id=$1 AND group_id=$2 AND binding=$3 AND expires_at>$4`
	if write && s.driver != sqliteDriver {
		query += operationWriteLock
	}
	var order reviewOrder
	var raw []byte
	started := time.Now()
	err := tx.QueryRowContext(ctx, query, id, groupID, binding, s.timestamp(now)).Scan(&raw, &order.initialCount)
	s.observeOverviewSQL(started, 1)
	if errors.Is(err, sql.ErrNoRows) {
		return order, collaboration.ErrInvalidCursor
	}
	if err != nil {
		return order, fmt.Errorf("load review order: %w", err)
	}
	if err := json.Unmarshal(raw, &order.ids); err != nil {
		return order, fmt.Errorf("decode review order: %w", err)
	}
	return order, nil
}

func (s *Rooms) resumeReviewOrder(ctx context.Context, scope GroupReviewScope, id, binding string, overview *GroupReviewOverview, matches []GroupReviewRow) (reviewOrder, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return reviewOrder{}, err
	}
	now := s.now().UTC()
	if err := s.authorizeReviewOrder(ctx, tx, scope, now, false); err != nil {
		_ = tx.Rollback()
		return reviewOrder{}, err
	}
	order, err := s.loadReviewOrder(ctx, tx, id, binding, overview.Group.ID, now, false)
	_ = tx.Rollback()
	if err != nil {
		return order, err
	}
	if !order.reconcile(matches) {
		return order, nil
	}
	// Only changed membership acquires a write lock. Reload under that lock so
	// simultaneous requests on different nodes cannot overwrite each other's IDs.
	tx, err = s.beginWrite(ctx)
	if err != nil {
		return order, err
	}
	defer func() { _ = tx.Rollback() }()
	now = s.now().UTC()
	started := time.Now()
	err = s.lockManagedGroup(ctx, tx, overview.Group.ID, now)
	s.observeOverviewSQL(started, 1)
	if err != nil {
		return order, err
	}
	now = s.now().UTC()
	if err := s.authorizeReviewOrder(ctx, tx, scope, now, true); err != nil {
		return order, err
	}
	order, err = s.loadReviewOrder(ctx, tx, id, binding, overview.Group.ID, now, true)
	if err != nil {
		return order, err
	}
	if !order.reconcile(matches) {
		return order, nil
	}
	if len(order.ids) > reviewOrderMaxSlots {
		return order, collaboration.ErrInvalidCursor
	}
	encoded, _ := json.Marshal(order.ids)
	started = time.Now()
	_, err = tx.ExecContext(ctx, `UPDATE group_review_orders SET room_ids=$2 WHERE id=$1`, id, string(encoded))
	s.observeOverviewSQL(started, 0)
	if err != nil {
		return order, fmt.Errorf("update review order: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return order, fmt.Errorf("commit review order update: %w", err)
	}
	return order, nil
}

// Keep each known ID in its original slot, including temporarily unmatched
// rooms. Only the current authorized match map supplies visible rows. This
// monotonic order is safe to merge even when node snapshots complete out of order.
func (o *reviewOrder) reconcile(matches []GroupReviewRow) bool {
	known := make(map[string]bool, len(o.ids))
	for _, id := range o.ids {
		known[id] = true
	}
	previous := len(o.ids)
	for _, row := range matches {
		if !known[row.ID] {
			o.ids = append(o.ids, row.ID)
			known[row.ID] = true
		}
	}
	return len(o.ids) != previous
}

func (o reviewOrder) page(matches []GroupReviewRow, offset, limit int, overview *GroupReviewOverview, id string) []GroupReviewRow {
	byID := make(map[string]GroupReviewRow, len(matches))
	for _, r := range matches {
		byID[r.ID] = r
	}
	rows := make([]GroupReviewRow, 0, limit)
	for i, roomID := range o.ids {
		row, ok := byID[roomID]
		if !ok {
			continue
		}
		if i >= o.initialCount {
			overview.NewMatches++
		}
		if i < offset {
			overview.PageStart++
			continue
		}
		if i < offset+limit {
			rows = append(rows, row)
		} else if overview.NextCursor == nil {
			overview.NextCursor = new(reviewOrderCursor(id, i-i%limit))
		}
	}
	return rows
}

func (s *Rooms) PruneGroupReviewOrders(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM group_review_orders WHERE expires_at<=$1`, s.timestamp(now.UTC())); err != nil {
		return fmt.Errorf("prune review orders: %w", err)
	}
	return nil
}

func (s *Rooms) authorizeReviewOrder(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, now time.Time, write bool) error {
	started := time.Now()
	_, err := s.resolveGroupReview(ctx, tx, scope, now, write)
	s.observeOverviewSQL(started, 1)
	return err
}
