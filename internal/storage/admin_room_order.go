package storage

import (
	"encoding/base64"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const (
	sortAlias    = "alias"
	sortCreated  = "created_at"
	sortActivity = "last_activity_at"
	orderAsc     = "asc"
	orderDesc    = "desc"
)

// AdminRoomOrder defines the ordering and cursor format for the room list.
// Its zero value preserves the original descending-ID order.
type AdminRoomOrder struct {
	field     string
	direction string
}

func ParseAdminRoomOrder(field, direction string) (AdminRoomOrder, error) {
	switch field {
	case "":
		if direction == "" {
			return AdminRoomOrder{}, nil
		}
	case sortAlias, sortCreated, sortActivity:
		if direction == "" {
			direction = orderAsc
		}
		if direction == orderAsc || direction == orderDesc {
			return AdminRoomOrder{field: field, direction: direction}, nil
		}
	}
	return AdminRoomOrder{}, collaboration.ErrInvalidRequest
}

func (o AdminRoomOrder) Cursor(room RoomSummary) string {
	var value string
	switch o.field {
	case sortAlias:
		value = room.Alias
	case sortCreated:
		value = room.CreatedAt.Format(time.RFC3339Nano)
	case sortActivity:
		value = room.LastActivityAt.Format(time.RFC3339Nano)
	default:
		return room.ID
	}
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join([]string{o.field, o.direction, value, room.ID}, "|")))
}

func (o AdminRoomOrder) boundary(store *Rooms, cursor string) ([]any, error) {
	const maxCursorLength = 256
	if cursor == "" {
		return nil, nil
	}
	if o.field == "" {
		if !validID(cursor) {
			return nil, collaboration.ErrInvalidCursor
		}
		return []any{cursor}, nil
	}
	if len(cursor) > maxCursorLength {
		return nil, collaboration.ErrInvalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.Split(string(raw), "|")
	if err != nil || len(parts) != 4 || parts[0] != o.field || parts[1] != o.direction || !validID(parts[3]) {
		return nil, collaboration.ErrInvalidCursor
	}
	if o.field == sortAlias {
		return []any{parts[2], parts[3]}, nil
	}
	stamp, err := time.Parse(time.RFC3339Nano, parts[2])
	if err != nil {
		return nil, collaboration.ErrInvalidCursor
	}
	return []any{store.timestamp(stamp), parts[3]}, nil
}

func (o AdminRoomOrder) query(after bool) string {
	const selectRooms = `
SELECT r.id,r.alias,r.status,r.created_at,r.last_activity_at,r.closed_at,d.revision
FROM rooms r JOIN document_heads d ON d.room_id=r.id
WHERE r.alias LIKE $1 ESCAPE '!'`
	const limit = " LIMIT $2"
	var columns string
	switch o.field {
	case sortAlias:
		columns = "r.alias"
	case sortCreated:
		columns = "r.created_at"
	case sortActivity:
		columns = "r.last_activity_at"
	default:
		if after {
			return selectRooms + " AND r.id < $3 ORDER BY r.id DESC" + limit
		}
		return selectRooms + " ORDER BY r.id DESC" + limit
	}
	direction, comparison := " ASC", " > "
	if o.direction == orderDesc {
		direction, comparison = " DESC", " < "
	}
	var query strings.Builder
	query.WriteString(selectRooms)
	if after {
		query.WriteString(" AND (")
		query.WriteString(columns)
		query.WriteString(",r.id)")
		query.WriteString(comparison)
		query.WriteString("($3,$4)")
	}
	query.WriteString(" ORDER BY ")
	query.WriteString(columns)
	query.WriteString(direction)
	query.WriteString(",r.id")
	query.WriteString(direction)
	query.WriteString(limit)
	return query.String()
}
