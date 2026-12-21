package transport

import (
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (h *roomHTTP) admitEdit(state storage.RoomAccess, clientID string, handle presence.Handle) collaboration.EditAdmission {
	return func() (func(bool), error) {
		finish, err := h.presence.HoldEdit(presenceIdentity(state, clientID), presenceRules(state), handle, time.Now())
		if err != nil {
			return nil, fmt.Errorf("reserve edit admission: %w", err)
		}
		return func(committed bool) {
			for _, notice := range finish(committed, time.Now()) {
				h.hub.Publish(state.Room.Alias, notice)
			}
		}, nil
	}
}
