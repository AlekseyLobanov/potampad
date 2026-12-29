package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func reviewWindowLength(window string) (time.Duration, error) {
	switch window {
	case "", groupReviewDefaultWindow:
		return groupReviewShortWindow, nil
	case "60m":
		return time.Hour, nil
	case reviewAll:
		return 0, nil
	default:
		return 0, collaboration.ErrInvalidRequest
	}
}

type GroupReviewActionSummary struct {
	OpenRooms         int    `json:"open_rooms"`
	ExecutionEligible int    `json:"execution_eligible"`
	Execution         string `json:"execution"`
	Admission         string `json:"admission"`
}

func summarizeGroupReviewActions(rows []GroupReviewRow, admin bool) GroupReviewActionSummary {
	var summary GroupReviewActionSummary
	var executing, admitted int
	for _, row := range rows {
		if row.Status == ManagedClosed {
			continue
		}
		summary.OpenRooms++
		if !row.AdmissionLocked {
			admitted++
		}
		if row.ExecutionAvailable && (admin || row.ReviewerCanToggleExecution) {
			summary.ExecutionEligible++
			if row.ExecutionEnabled {
				executing++
			}
		}
	}
	summary.Execution = reviewToggleSummary(executing, summary.ExecutionEligible)
	summary.Admission = reviewToggleSummary(admitted, summary.OpenRooms)
	return summary
}

func reviewToggleSummary(on, total int) string {
	switch {
	case total == 0:
		return reviewContextUnavailable
	case on == 0:
		return "off"
	case on == total:
		return "on"
	default:
		return "mixed"
	}
}

type GroupReviewRoomLink struct {
	RoomID string `json:"room_id"`
	Title  string `json:"title"`
	Alias  string `json:"alias"`
}

type GroupReviewRoomLinks struct {
	Rooms []GroupReviewRoomLink `json:"rooms"`
}

func (s *Rooms) GetGroupReviewRoomLinks(ctx context.Context, groupID string) (GroupReviewRoomLinks, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return GroupReviewRoomLinks{}, err
	}
	defer func() { _ = tx.Rollback() }()
	group, err := s.readRoomGroup(ctx, tx, groupID, s.now().UTC())
	if err != nil {
		return GroupReviewRoomLinks{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,e.title,r.alias FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE e.group_id=$1 ORDER BY r.id`, group.ID)
	if err != nil {
		return GroupReviewRoomLinks{}, fmt.Errorf("list room links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	links := GroupReviewRoomLinks{Rooms: []GroupReviewRoomLink{}}
	for rows.Next() {
		var link GroupReviewRoomLink
		if err := rows.Scan(&link.RoomID, &link.Title, &link.Alias); err != nil {
			return GroupReviewRoomLinks{}, fmt.Errorf("read room link: %w", err)
		}
		links.Rooms = append(links.Rooms, link)
	}
	if err := rows.Err(); err != nil {
		return GroupReviewRoomLinks{}, fmt.Errorf("iterate room links: %w", err)
	}
	return links, nil
}
