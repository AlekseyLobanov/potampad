package storage

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

const initialClassroomCursor = "00000000-0000-0000-0000-000000000000"

// ClassroomPage uses a stable creation-time/ID cursor, including if its row was deleted.
type ClassroomPage struct {
	Cursor    string
	Limit     int
	GroupID   string
	Status    string
	Alias     string
	Sort      string
	Direction string
}

func ClassroomCursor(created time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(created.Format(time.RFC3339Nano) + "|" + id))
}

func (s *Rooms) classroomCursor(page ClassroomPage) (any, string, error) {
	const maxPage = 101
	if page.Limit < 1 || page.Limit > maxPage {
		return nil, "", collaboration.ErrInvalidRequest
	}
	if page.Cursor == "" {
		return s.timestamp(time.Unix(0, 0)), initialClassroomCursor, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(page.Cursor)
	const partsCount = 2
	parts := strings.SplitN(string(raw), "|", partsCount)
	if err != nil || len(parts) != partsCount || !validID(parts[1]) {
		return nil, "", collaboration.ErrInvalidCursor
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return nil, "", collaboration.ErrInvalidCursor
	}
	return s.timestamp(at), strings.ToLower(parts[1]), nil
}

func (s *Rooms) ListRoomGroups(ctx context.Context, page ClassroomPage) ([]RoomGroup, error) {
	at, id, err := s.classroomCursor(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,notes,version,created_at,expires_at FROM room_groups WHERE deleting_at IS NULL AND (expires_at IS NULL OR expires_at>$1) AND (created_at>$2 OR (created_at=$2 AND id>$3)) ORDER BY created_at,id LIMIT $4`, s.timestamp(time.Now()), at, id, page.Limit)
	if err != nil {
		return nil, fmt.Errorf("list room groups: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []RoomGroup{}
	for rows.Next() {
		var group RoomGroup
		var created timestampValue
		var expires *timestampValue
		if err := rows.Scan(&group.ID, &group.Title, &group.Notes, &group.Version, &created, &expires); err != nil {
			return nil, fmt.Errorf("decode room group: %w", err)
		}
		group.CreatedAt = created.Time
		if expires != nil {
			group.ExpiresAt = &expires.Time
		}
		result = append(result, group)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate room groups: %w", err)
	}
	return result, nil
}

const managedRoomColumns = `SELECT r.id,r.alias,r.status,r.created_at,e.group_id,COALESCE(e.title,''),COALESCE(e.notes,''),COALESCE(e.version,0),e.begin_at,e.end_at,e.time_limit_ms,e.max_users,p.policy_json,
r.interview_started_at,(SELECT MAX(recorded_at) FROM room_events v WHERE v.room_id=r.id AND v.event_type='edit.accepted'),e.deadline_at,r.closed_at,COALESCE(e.close_reason,CASE WHEN r.closed_by IS NOT NULL THEN 'reviewer_closed' END),
(SELECT COUNT(*) FROM participants a WHERE a.room_id=r.id AND a.role='participant'),
(SELECT COUNT(*) FROM room_admissions a WHERE a.room_id=r.id AND a.revoked_at IS NULL),h.revision,
(SELECT COUNT(*) FROM execution_runs x WHERE x.room_id=r.id),h.size_bytes
FROM rooms r JOIN document_heads h ON h.room_id=r.id JOIN room_settings p ON p.room_id=r.id LEFT JOIN room_extensions e ON e.room_id=r.id LEFT JOIN room_groups g ON g.id=e.group_id `
const managedRoomVisible = `(e.group_id IS NULL OR (g.id IS NOT NULL AND g.deleting_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>$1)))`

type classroomScanner interface{ Scan(...any) error }

func scanManagedRoom(row classroomScanner, now time.Time) (ManagedRoom, error) {
	var room ManagedRoom
	var created timestampValue
	var begin, end, start, last, deadline, closed *timestampValue
	var policyJSON []byte
	err := row.Scan(&room.ID, &room.Alias, &room.Status, &created, &room.GroupID, &room.Title, &room.Notes, &room.Version, &begin, &end, &room.TimeLimitMS, &room.MaxUsers, &policyJSON, &start, &last, &deadline, &closed, &room.Summary.CloseReason, &room.Summary.ParticipantCount, &room.Summary.ActiveSeats, &room.Summary.Revision, &room.Summary.RunCount, &room.Summary.SizeBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedRoom{}, ErrRoomNotFound
	}
	if err != nil {
		return ManagedRoom{}, fmt.Errorf("decode managed room: %w", err)
	}
	room.CreatedAt = created.Time
	room.RoomURL = "/r/" + room.Alias
	room.BeginAt, room.EndAt = classroomTime(begin), classroomTime(end)
	room.Summary.FirstJoinAt, room.Summary.LastEditAt = classroomTime(start), classroomTime(last)
	room.Summary.DeadlineAt, room.Summary.ClosedAt = classroomTime(deadline), classroomTime(closed)
	if room.Status != ManagedClosed {
		switch {
		case begin != nil && now.Before(begin.Time):
			room.Status = ManagedScheduled
		case start != nil:
			room.Status = ManagedRunning
		default:
			room.Status = ManagedWaiting
		}
	}

	var policy settings.Policy
	if err := json.Unmarshal(policyJSON, &policy); err != nil {
		return ManagedRoom{}, fmt.Errorf("decode managed policy: %w", err)
	}
	room.EffectivePolicy = settings.ProjectPolicy(policy, true)
	return room, nil
}

func classroomTime(value *timestampValue) *time.Time {
	if value == nil {
		return nil
	}
	return &value.Time
}

func (s *Rooms) GetManagedRoom(ctx context.Context, id string) (ManagedRoom, error) {
	if !validID(id) {
		return ManagedRoom{}, ErrRoomNotFound
	}
	now := time.Now().UTC()
	return scanManagedRoom(s.db.QueryRowContext(ctx, managedRoomColumns+" WHERE "+managedRoomVisible+" AND r.id=$2", s.timestamp(now), strings.ToLower(id)), now)
}

func (s *Rooms) ListManagedRooms(ctx context.Context, page ClassroomPage) ([]ManagedRoom, error) {
	page.GroupID = strings.ToLower(page.GroupID)
	if err := validateManagedSort(page); err != nil {
		return nil, err
	}
	switch page.Status {
	case "", ManagedScheduled, ManagedWaiting, ManagedRunning, ManagedClosed:
	default:
		return nil, collaboration.ErrInvalidRequest
	}
	now := time.Now().UTC()
	if page.GroupID != "" {
		if _, err := s.GetRoomGroup(ctx, page.GroupID); err != nil {
			return nil, err
		}
	}
	const base = managedRoomColumns + ` WHERE ` + managedRoomVisible + ` AND ($2='' OR CAST(e.group_id AS TEXT)=$2) AND ($3='' OR r.alias=$3)
AND ($4='' OR (CASE WHEN r.status='closed' THEN 'closed' WHEN e.begin_at>$1 THEN 'scheduled' WHEN r.interview_started_at IS NOT NULL THEN 'running' ELSE 'waiting' END)=$4)`
	suffix, args, err := s.managedSortQuery(page)
	if err != nil {
		return nil, err
	}
	params := append([]any{s.timestamp(now), page.GroupID, page.Alias, page.Status}, args...)
	rows, err := s.db.QueryContext(ctx, base+suffix, params...)
	if err != nil {
		return nil, fmt.Errorf("list managed rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []ManagedRoom{}
	for rows.Next() {
		room, err := scanManagedRoom(rows, now)
		if err != nil {
			return nil, err
		}
		result = append(result, room)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate managed rooms: %w", err)
	}
	return result, nil
}

type GroupSummary struct {
	Total        int64            `json:"total"`
	Statuses     map[string]int64 `json:"statuses"`
	CloseReasons map[string]int64 `json:"close_reasons"`
}

func (s *Rooms) RoomGroupSummary(ctx context.Context, id string) (GroupSummary, error) {
	id = strings.ToLower(id)
	if _, err := s.GetRoomGroup(ctx, id); err != nil {
		return GroupSummary{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT CASE WHEN r.status='closed' THEN 'closed' WHEN e.begin_at>$2 THEN 'scheduled' WHEN r.interview_started_at IS NOT NULL THEN 'running' ELSE 'waiting' END,CASE WHEN r.status='closed' THEN COALESCE(e.close_reason,CASE WHEN r.closed_by IS NOT NULL THEN 'reviewer_closed' ELSE '' END) ELSE '' END,COUNT(*) FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE e.group_id=$1 GROUP BY 1,2`, id, s.timestamp(time.Now()))
	if err != nil {
		return GroupSummary{}, fmt.Errorf("read group summary: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := GroupSummary{Statuses: map[string]int64{ManagedScheduled: 0, ManagedWaiting: 0, ManagedRunning: 0, ManagedClosed: 0}, CloseReasons: map[string]int64{}}
	for rows.Next() {
		var status, reason string
		var count int64
		if err := rows.Scan(&status, &reason, &count); err != nil {
			return GroupSummary{}, fmt.Errorf("decode group summary: %w", err)
		}
		result.Total += count
		result.Statuses[status] += count
		if reason != "" {
			result.CloseReasons[reason] += count
		}
	}
	if err := rows.Err(); err != nil {
		return GroupSummary{}, fmt.Errorf("iterate group summary: %w", err)
	}
	return result, nil
}

const (
	sortTitle           = "title"
	sortRoomActivity    = "activity"
	sortStatus          = "status"
	statusScheduledRank = 0
	statusWaitingRank   = 1
	statusRunningRank   = 2
	statusClosedRank    = 3
)

const (
	lastEditSort = "(SELECT MAX(recorded_at) FROM room_events v WHERE v.room_id=r.id AND v.event_type='edit.accepted')"
	statusSort   = "(CASE WHEN r.status='closed' THEN 3 WHEN e.begin_at>$1 THEN 0 WHEN r.interview_started_at IS NOT NULL THEN 2 ELSE 1 END)"
	titleSort    = "COALESCE(NULLIF(e.title,''),r.alias)"
)

type managedCursor struct {
	Sort      string `json:"sort"`
	Direction string `json:"direction"`
	Key       string `json:"key"`
	Empty     bool   `json:"empty"`
	ID        string `json:"id"`
}

func validateManagedSort(page ClassroomPage) error {
	if page.Limit < 1 || page.Limit > 101 {
		return collaboration.ErrInvalidRequest
	}
	switch page.Sort {
	case "":
		if page.Direction != "" {
			return collaboration.ErrInvalidRequest
		}
	case sortTitle, sortRoomActivity, sortStatus:
		if page.Direction != "asc" && page.Direction != "desc" {
			return collaboration.ErrInvalidRequest
		}
	default:
		return collaboration.ErrInvalidRequest
	}
	return nil
}

func managedStatusRank(status string) string {
	switch status {
	case ManagedScheduled:
		return "0"
	case ManagedWaiting:
		return "1"
	case ManagedRunning:
		return "2"
	default:
		return "3"
	}
}

func ManagedRoomCursor(page ClassroomPage, room ManagedRoom) string {
	if page.Sort == "" {
		return ClassroomCursor(room.CreatedAt, room.ID)
	}
	c := managedCursor{Sort: page.Sort, Direction: page.Direction, ID: room.ID}
	switch page.Sort {
	case sortTitle:
		c.Key = room.Title
		if c.Key == "" {
			c.Key = room.Alias
		}
	case sortStatus:
		c.Key = managedStatusRank(room.Status)
	case sortRoomActivity:
		c.Empty = room.Summary.LastEditAt == nil
		if !c.Empty {
			c.Key = room.Summary.LastEditAt.Format(time.RFC3339Nano)
		}
	}
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (s *Rooms) decodeManagedCursor(page ClassroomPage) (managedCursor, any, error) {
	var c managedCursor
	raw, err := base64.RawURLEncoding.DecodeString(page.Cursor)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Sort != page.Sort || c.Direction != page.Direction || !validID(c.ID) || (c.Empty && page.Sort != sortRoomActivity) {
		return c, nil, collaboration.ErrInvalidCursor
	}
	if c.Empty {
		return c, nil, nil
	}
	switch page.Sort {
	case sortTitle:
		return c, c.Key, nil
	case sortStatus:
		switch c.Key {
		case "0":
			return c, statusScheduledRank, nil
		case "1":
			return c, statusWaitingRank, nil
		case "2":
			return c, statusRunningRank, nil
		case "3":
			return c, statusClosedRank, nil
		}
	case sortRoomActivity:
		at, err := time.Parse(time.RFC3339Nano, c.Key)
		if err == nil {
			return c, s.timestamp(at), nil
		}
	}
	return c, nil, collaboration.ErrInvalidCursor
}

// managedSortQuery only interpolates fixed SQL expressions, comparison
// operators and direction selected from validated values.
func (s *Rooms) managedSortQuery(page ClassroomPage) (string, []any, error) {
	if page.Sort == "" {
		at, id, err := s.classroomCursor(page)
		return " AND (r.created_at>$5 OR (r.created_at=$5 AND r.id>$6)) ORDER BY r.created_at,r.id LIMIT $7", []any{at, id, page.Limit}, err
	}
	expr := titleSort
	switch page.Sort {
	case sortStatus:
		expr = statusSort
	case sortRoomActivity:
		expr = lastEditSort
	}
	direction, operator := "ASC", ">"
	if page.Direction == "desc" {
		direction, operator = "DESC", "<"
	}
	order := " ORDER BY (" + expr + " IS NULL)," + expr + " " + direction + ",r.id"
	if page.Cursor == "" {
		return order + " LIMIT $5", []any{page.Limit}, nil
	}
	c, key, err := s.decodeManagedCursor(page)
	if err != nil {
		return "", nil, err
	}
	if c.Empty {
		return " AND " + expr + " IS NULL AND r.id>$5" + order + " LIMIT $6", []any{c.ID, page.Limit}, nil
	}
	seek := " AND (" + expr + " IS NULL OR " + expr + operator + "$5 OR (" + expr + "=$5 AND r.id>$6))"
	return seek + order + " LIMIT $7", []any{key, c.ID, page.Limit}, nil
}
