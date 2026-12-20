package transport

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"example.com/potampad/backend/internal/access"
	"example.com/potampad/backend/internal/collaboration"
	"example.com/potampad/backend/internal/presence"
	"example.com/potampad/backend/internal/realtime"
	"example.com/potampad/backend/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	streamPollInterval = time.Second
	streamWriteTimeout = 5 * time.Second
)

type eventStream struct {
	response http.ResponseWriter
	control  *http.ResponseController
}

func (h *roomHTTP) events(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	if origin := c.GetHeader("Origin"); origin != "" && !sameOrigin(origin, h.origin) {
		writeAPIError(c, http.StatusForbidden, "invalid_origin", "Origin does not match the public URL")
		return
	}
	cursor, err := strconv.ParseInt(c.Query("after_event_seq"), 10, 64)
	if err != nil {
		roomError(c, collaboration.ErrInvalidCursor)
		return
	}
	clientID := c.Query("client_id")
	subscription := h.hub.Subscribe(actor.Alias)
	defer subscription.Close()
	first, err := h.service.Edits().Sync(c.Request.Context(), actor, clientID, cursor, collaboration.MaxSyncPage)
	if err != nil {
		if errors.Is(err, access.ErrRoomClosed) {
			c.Status(http.StatusNoContent)
		} else {
			roomError(c, err)
		}
		return
	}
	state, ok := h.readAccount(c)
	if !ok {
		return
	}
	handle, ok := h.attachStream(c, state, clientID)
	if !ok {
		return
	}
	defer h.detachStream(actor.Alias, handle)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", noStore)
	c.Header("X-Accel-Buffering", "no")
	stream := eventStream{response: c.Writer, control: http.NewResponseController(c.Writer)}
	if !stream.write(": connected\n\n") || !stream.sendPage(first) {
		return
	}
	watch := streamWatch{
		actor: actor, clientID: clientID, subscription: subscription, handle: handle,
		heartbeat: state.Policy.Presence.HeartbeatInterval,
	}
	h.runEvents(c, stream, watch, first)
}

func (h *roomHTTP) attachStream(c *gin.Context, state storage.RoomAccess, clientID string) (presence.Handle, bool) {
	if state.Room.Status != access.OpenStatus {
		return presence.Handle{}, true
	}
	handle, notices, err := h.presence.Connect(presence.Identity{
		Room: state.Room.Alias, ClientID: clientID, ParticipantID: state.Session.ParticipantID,
		DisplayName: state.Session.DisplayName, Revision: state.Document.Revision, HTTP: true,
	}, presenceRules(state), time.Now())
	for _, notice := range notices {
		h.hub.Publish(state.Room.Alias, notice)
	}
	if err != nil {
		presenceError(c, err)
		return presence.Handle{}, false
	}
	h.hub.Notify(state.Room.Alias)
	return handle, true
}

func (h *roomHTTP) detachStream(alias string, handle presence.Handle) {
	if notice, ok := h.presence.Disconnect(handle); ok {
		h.hub.Publish(alias, notice)
	}
}

type streamWatch struct {
	actor        collaboration.Actor
	clientID     string
	subscription *realtime.Subscription
	handle       presence.Handle
	heartbeat    time.Duration
}

func (h *roomHTTP) runEvents(c *gin.Context, stream eventStream, watch streamWatch, page collaboration.SyncPage) {
	poll := time.NewTicker(streamPollInterval)
	defer poll.Stop()
	nextHeartbeat := time.Now().Add(watch.heartbeat)
	ctx := c.Request.Context()
	for {
		if watch.handle.Generation != 0 && !h.presence.Current(watch.handle) {
			return
		}
		var notice presence.Notice
		if !page.HasMore {
			select {
			case <-ctx.Done():
				return
			case <-h.service.StreamsDone():
				return
			case notice = <-watch.subscription.Notices:
			case <-watch.subscription.Wake:
			case now := <-poll.C:
				h.sweepPresence(watch.actor.Alias, now)
				if !now.Before(nextHeartbeat) {
					if !stream.write(": heartbeat\n\n") {
						return
					}
					nextHeartbeat = now.Add(watch.heartbeat)
				}
			}
		}
		next, err := h.service.Edits().Sync(ctx, watch.actor, watch.clientID, page.NextEventSeq, collaboration.MaxSyncPage)
		if err != nil {
			if errors.Is(err, access.ErrRoomClosed) {
				stream.send("access.closed", "", presence.Notice{ProtocolVersion: 1, Type: "access.closed", Payload: struct{}{}})
			}
			return
		}
		if !stream.sendPage(next) || (notice.Type != "" && !stream.send(notice.Type, "", notice)) {
			return
		}
		page = next
	}
}

func (s eventStream) sendPage(page collaboration.SyncPage) bool {
	for _, event := range page.Events {
		if !s.send(event.Type, strconv.FormatInt(event.EventSeq, 10), event) {
			return false
		}
	}
	return true
}

func (s eventStream) send(kind, id string, value any) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	line := fmt.Sprintf("event: %s\ndata: %s\n\n", kind, data)
	if id != "" {
		line = "id: " + id + "\n" + line
	}
	return s.write(line)
}

func (s eventStream) write(value string) bool {
	if err := s.control.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	if _, err := fmt.Fprint(s.response, value); err != nil {
		return false
	}
	return s.control.Flush() == nil
}
