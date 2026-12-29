package storage

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const (
	reviewLastEdit     = "last_edit"
	reviewHidden       = "hidden"
	reviewDisconnected = "disconnected"
	reviewUnfocused    = "unfocused"
	reviewSortRuns     = "runs"
	reviewElapsed      = "elapsed"
	reviewRemaining    = "remaining"
	reviewAll          = "all"
	reviewContext      = "context"
	reviewPageHidden   = "page_hidden"
)

// GroupReviewPage applies presentation options to the authorized compact group
// snapshot. Totals always describe the entire group, independent of filters.
type GroupReviewPage struct {
	Sort, Direction, Search, Filter, Cursor, Window, Order string
	Limit                                                  int
}

func (p *GroupReviewPage) normalize() error {
	if p.Limit < 0 || p.Limit > 100 || (p.Cursor != "" && p.Limit == 0) {
		return collaboration.ErrInvalidRequest
	}
	if p.Sort == "" {
		p.Sort = reviewLastEdit
	}
	if !slices.Contains([]string{sortTitle, sortStatus, reviewLastEdit, reviewHidden, reviewDisconnected, reviewUnfocused, reviewSortRuns, reviewElapsed, reviewRemaining}, p.Sort) {
		return collaboration.ErrInvalidRequest
	}
	if p.Direction == "" {
		p.Direction = orderDesc
		if p.Sort == sortTitle || p.Sort == sortStatus || p.Sort == reviewRemaining {
			p.Direction = orderAsc
		}
	}
	if p.Direction != orderAsc && p.Direction != orderDesc {
		return collaboration.ErrInvalidRequest
	}
	if p.Filter == "" {
		p.Filter = reviewAll
	}
	if !slices.Contains([]string{reviewAll, ManagedWaiting, ManagedScheduled, ManagedRunning, "editing", "idle", "connection_lost", reviewPageHidden, ManagedClosed, reviewContext}, p.Filter) {
		return collaboration.ErrInvalidRequest
	}
	p.Search = strings.ToLower(strings.TrimSpace(p.Search))
	if p.Window == "" {
		p.Window = groupReviewDefaultWindow
	}
	return nil
}

func (o *GroupReviewOverview) Page(p GroupReviewPage) error {
	if err := p.normalize(); err != nil {
		return err
	}
	rows := slices.DeleteFunc(o.Rows, func(r GroupReviewRow) bool {
		return !strings.Contains(strings.ToLower(r.Title+" "+r.Alias), p.Search) || !reviewMatchesFilter(r, p.Filter)
	})
	slices.SortFunc(rows, func(a, b GroupReviewRow) int { return compareReviewRows(a, b, p.Sort, p.Direction) })
	o.Matched = len(rows)
	// Bind a cursor to the authorized group and to the presentation parameters.
	// A cursor never provides access to another room or to another snapshot.
	digest := sha256.Sum256([]byte(strings.Join([]string{o.Group.ID, p.Window, p.Sort, p.Direction, p.Search, p.Filter}, "\x00")))
	prefix := hex.EncodeToString(digest[:]) + ":"
	if p.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		id, ok := strings.CutPrefix(string(decoded), prefix)
		if err != nil || !ok || !validID(id) {
			return collaboration.ErrInvalidCursor
		}
		index := slices.IndexFunc(rows, func(r GroupReviewRow) bool { return r.ID == id })
		if index < 0 {
			return collaboration.ErrInvalidCursor
		}
		rows = rows[index+1:]
	}
	if p.Limit > 0 && len(rows) > p.Limit {
		rows = rows[:p.Limit]
		o.NextCursor = new(base64.RawURLEncoding.EncodeToString([]byte(prefix + rows[len(rows)-1].ID)))
	}
	o.Rows = rows
	return nil
}

func reviewMatchesFilter(row GroupReviewRow, filter string) bool {
	if filter == reviewAll {
		return true
	}
	if filter == reviewContext {
		return row.Hidden.Count > 0 || row.Hidden.DurationMS > 0 || row.Unfocused.Count > 0 || row.Unfocused.DurationMS > 0 || row.Disconnected.Count > 0 || row.Disconnected.DurationMS > 0
	}
	return row.Status == filter
}

func compareReviewRows(a, b GroupReviewRow, sort, direction string) int {
	var result int
	if sort == sortTitle || sort == sortStatus {
		x, y := a.Status, b.Status
		if sort == sortTitle {
			x, y = a.Title, b.Title
			if x == "" {
				x = a.Alias
			}
			if y == "" {
				y = b.Alias
			}
		}
		result = strings.Compare(strings.ToLower(x), strings.ToLower(y))
	} else {
		x, y := reviewSortNumber(a, sort), reviewSortNumber(b, sort)
		if x == nil && y != nil {
			return 1
		}
		if y == nil && x != nil {
			return -1
		}
		if x != nil && y != nil {
			result = cmp.Compare(*x, *y)
		}
	}
	if result != 0 {
		if direction == orderDesc {
			return -result
		}
		return result
	}
	return strings.Compare(a.ID, b.ID)
}

func reviewSortNumber(r GroupReviewRow, sort string) *int64 {
	switch sort {
	case reviewLastEdit:
		if r.LastStudentEditAt != nil {
			return new(r.LastStudentEditAt.UnixMicro())
		}
	case reviewElapsed:
		return r.ElapsedMS
	case reviewRemaining:
		return r.RemainingMS
	case reviewSortRuns:
		return new(int64(r.RunCount))
	case reviewHidden, reviewDisconnected, reviewUnfocused:
		if r.ContextQuality == "disabled" || r.ContextQuality == reviewContextUnavailable {
			return nil
		}
		switch sort {
		case reviewHidden:
			return &r.Hidden.DurationMS
		case reviewDisconnected:
			return &r.Disconnected.DurationMS
		default:
			return &r.Unfocused.DurationMS
		}
	}
	return nil
}
