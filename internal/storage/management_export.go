package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/export"
)

// ReadExportAsPrincipal rechecks global API credentials in the same read
// snapshot as the export. Revocation after snapshot establishment does not
// interrupt that export. An admin principal must already be verified by admin.
func (s *Rooms) ReadExportAsPrincipal(ctx context.Context, id string, principal Principal, raw string, now time.Time) (_ export.Cut, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("export", time.Now(), &metricsErr)
	}
	if !validID(id) {
		return export.Cut{}, ErrRoomNotFound
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return export.Cut{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if principal.Kind == PrincipalAPI {
		digest := access.Hash(raw)
		var found string
		// FOR SHARE is intentionally absent: this is a read-only snapshot.
		err := tx.QueryRowContext(ctx, "SELECT id FROM api_tokens WHERE id=$1 AND digest=$2 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>$3)", principal.ID, digest[:], s.timestamp(now)).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return export.Cut{}, access.ErrAPIRequired
		}
		if err != nil {
			return export.Cut{}, fmt.Errorf("check export API principal: %w", err)
		}
	} else if principal.Kind != PrincipalAdmin {
		return export.Cut{}, access.ErrAPIRequired
	}
	state, err := s.globalExportCut(ctx, tx, id)
	if err != nil {
		return export.Cut{}, err
	}
	return s.readExportCut(ctx, tx, state)
}

func (s *Rooms) globalExportCut(ctx context.Context, tx *sql.Tx, id string) (historyCut, error) {
	var state RoomAccess
	var policy []byte
	var created timestampValue
	var started, closed *timestampValue
	err := tx.QueryRowContext(ctx, `SELECT r.id,r.alias,r.status,r.created_at,r.admission_locked,r.interview_started_at,r.closed_at,r.review_seq,d.content,d.language,d.revision,d.event_seq,p.policy_json
 FROM rooms r JOIN document_heads d ON d.room_id=r.id JOIN room_settings p ON p.room_id=r.id WHERE r.id=$1`, id).Scan(&state.Room.ID, &state.Room.Alias, &state.Room.Status, &created, &state.Room.AdmissionLocked, &started, &closed, &state.ReviewSeq, &state.Document.Text, &state.Document.Language, &state.Document.Revision, &state.Document.EventSeq, &policy)
	if errors.Is(err, sql.ErrNoRows) {
		return historyCut{}, ErrRoomNotFound
	}
	if err != nil {
		return historyCut{}, fmt.Errorf("read global export room: %w", err)
	}
	if err := json.Unmarshal(policy, &state.Policy); err != nil {
		return historyCut{}, fmt.Errorf("decode global export policy: %w", err)
	}
	state.Room.CreatedAt = created.Time
	state.Room.Revision = state.Document.Revision
	state.Room.EventSeq = state.Document.EventSeq
	if started != nil {
		state.InterviewStartedAt = &started.Time
	}
	if closed != nil {
		state.ClosedAt = &closed.Time
	}
	return historyCut{state: state, event: state.Document.EventSeq, revision: state.Document.Revision}, nil
}
