package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"
)

// ClassroomExports assembles SELECT-only snapshots; HTTP must separately recheck
// the current admin cookie immediately before headers. PrincipalAdmin is trusted.
type ClassroomExports struct {
	rooms  *Rooms
	stages *export.ClassroomStager
}

func NewClassroomExports(rooms *Rooms, stages *export.ClassroomStager) *ClassroomExports {
	return &ClassroomExports{rooms: rooms, stages: stages}
}

func (s *ClassroomExports) PrepareGroupPack(ctx context.Context, p Principal, id string) (*PreparedClassroomArtifact, error) {
	if !s.Ready() {
		return nil, export.ErrArchiveStorage
	}
	id = strings.ToLower(id)
	info := ClassroomArtifactInfo{Filename: "potampad-group-" + id + ".zip", ContentType: "application/zip"}
	staged, err := s.stages.BuildContext(ctx, func(ctx context.Context, dst io.Writer) error {
		tx, err := s.rooms.beginRead(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		now := s.rooms.now().UTC().Truncate(time.Microsecond)
		info.AsOf = now
		if err = s.rooms.authorizeManagementMode(ctx, tx, p, now, false); err != nil {
			return err
		}
		group, err := s.rooms.readRoomGroup(ctx, tx, id, now)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(group)
		if err != nil {
			return fmt.Errorf("encode export group: %w", err)
		}
		files, err := s.files(ctx, tx, FileOwner{Scope: fileGroupScope, ID: id})
		if err != nil {
			return err
		}
		after := initialClassroomCursor
		total, closed := 0, 0
		pack := export.ClassroomPack{GroupID: id, AsOf: now.Format(time.RFC3339Nano), Group: raw, Datasets: files, Next: func(ctx context.Context) (*export.ClassroomRoom, error) {
			var roomID string
			err := tx.QueryRowContext(ctx, "SELECT room_id FROM room_extensions WHERE group_id=$1 AND room_id>$2 ORDER BY room_id LIMIT 1", id, after).Scan(&roomID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, fmt.Errorf("read export member: %w", err)
			}
			after = roomID
			room, err := s.room(ctx, tx, roomID, now)
			if err != nil {
				return nil, err
			}
			total++
			if room.Entry.IsFinal {
				closed++
			}
			return room, nil
		}}
		if err = export.WriteClassroomPack(ctx, dst, pack); err != nil {
			return fmt.Errorf("serialize group pack: %w", err)
		}
		info.IsFinal = total > 0 && closed == total
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("release group export snapshot: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("prepare group pack: %w", err)
	}
	info.Size = staged.Size()
	return &PreparedClassroomArtifact{service: s, principal: p, groupID: id, staged: staged, info: info}, nil
}

func (s *ClassroomExports) room(ctx context.Context, tx *sql.Tx, id string, now time.Time) (*export.ClassroomRoom, error) {
	managed, err := scanManagedRoom(tx.QueryRowContext(ctx, managedRoomColumns+" WHERE "+managedRoomVisible+" AND r.id=$2", s.rooms.timestamp(now), id), now)
	if err != nil {
		return nil, err
	}
	var status string
	if err = tx.QueryRowContext(ctx, "SELECT status FROM rooms WHERE id=$1", id).Scan(&status); err != nil {
		return nil, fmt.Errorf("read export room status: %w", err)
	}
	state, err := s.rooms.closureState(ctx, tx, Room{ID: id, Alias: managed.Alias, Status: status})
	if err != nil {
		return nil, err
	}
	boundary := historyCut{event: state.Document.EventSeq, revision: state.Document.Revision, state: state}
	if err = setReviewCut(ctx, tx, &boundary, nil); err != nil {
		return nil, err
	}
	cut, err := s.rooms.readExportCut(ctx, tx, boundary)
	if err != nil {
		return nil, err
	}
	cut.ExportedAt = now
	entry := export.PackRoom{RoomID: id, Status: managed.Status, IsFinal: status == ManagedClosed, EventSeq: boundary.event, ReviewSeq: boundary.review, Revision: boundary.revision, MetadataVersion: managed.Version}
	metadata := struct {
		ManagedRoom
		AsOf      string `json:"as_of"`
		IsFinal   bool   `json:"is_final"`
		EventSeq  int64  `json:"through_event_seq"`
		ReviewSeq int64  `json:"through_review_seq"`
	}{managed, now.Format(time.RFC3339Nano), entry.IsFinal, entry.EventSeq, entry.ReviewSeq}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("encode export metadata: %w", err)
	}
	environment, prelude, postlude, err := s.environment(ctx, tx, id, boundary)
	if err != nil {
		return nil, err
	}
	files, err := s.files(ctx, tx, FileOwner{Scope: fileRoomScope, ID: id})
	if err != nil {
		return nil, err
	}
	return &export.ClassroomRoom{Entry: entry, Metadata: raw, History: cut, Environment: environment, Prelude: prelude, Postlude: postlude, Datasets: files, Summary: classroomCSV(managed, entry, now)}, nil
}

func classroomStamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func classroomCSV(room ManagedRoom, entry export.PackRoom, now time.Time) []string {
	summary := room.Summary
	reason := ""
	if summary.CloseReason != nil {
		reason = *summary.CloseReason
	}
	number := func(v int64) string { return strconv.FormatInt(v, 10) }
	duration := ""
	if summary.FirstJoinAt != nil {
		end := now
		if summary.ClosedAt != nil {
			end = *summary.ClosedAt
		}
		duration = number(end.Sub(*summary.FirstJoinAt).Milliseconds())
	}
	return []string{room.ID, room.Alias, room.Title, room.Notes, room.Status, strconv.FormatBool(entry.IsFinal), room.CreatedAt.UTC().Format(time.RFC3339Nano), classroomStamp(summary.FirstJoinAt), classroomStamp(summary.LastEditAt), classroomStamp(summary.DeadlineAt), classroomStamp(summary.ClosedAt), reason, number(summary.ParticipantCount), number(summary.ActiveSeats), number(entry.Revision), number(entry.Revision), number(summary.RunCount), number(summary.SizeBytes), duration, number(entry.EventSeq), number(entry.ReviewSeq), number(entry.MetadataVersion), now.Format(time.RFC3339Nano)}
}

// Ready reports whether the shared staging lifecycle is currently running.
func (s *ClassroomExports) Ready() bool {
	flag := s.ReadyFlag()
	return flag != nil && flag.Load()
}

// ReadyFlag exposes the stager lifecycle for read-only atomic observation.
func (s *ClassroomExports) ReadyFlag() *atomic.Bool {
	if s == nil || s.rooms == nil || s.rooms.db == nil || s.stages == nil {
		return nil
	}
	return s.stages.ReadyFlag()
}
