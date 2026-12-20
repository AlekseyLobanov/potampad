package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/storage"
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
	started := time.Now()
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
	handle, err := h.connectPresence(state, clientID, true)
	if err != nil {
		presenceError(c, err)
		return
	}
	observations := h.metrics.stream(transportSSE, len(first.Events) != 0, started)
	through := first.HeadRevision
	defer func() { h.detachStream(c.Request.Context(), actor, handle, clientID, through) }()
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", noStore)
	c.Header("X-Accel-Buffering", "no")
	stream := eventStream{response: c.Writer, control: http.NewResponseController(c.Writer)}
	if !stream.write(": connected\n\n") || !sendPage(c.Request.Context(), stream, first) {
		return
	}
	watch := streamWatch{
		actor: actor, clientID: clientID, subscription: subscription, handle: handle,
		heartbeat:    state.Policy.Presence.HeartbeatInterval,
		observations: observations, started: started,
	}
	through = h.runEvents(c.Request.Context(), stream, watch, first)
}

func (h *roomHTTP) connectPresence(state storage.RoomAccess, clientID string, httpMode bool) (presence.Handle, error) {
	if state.Room.Status != access.OpenStatus {
		return presence.Handle{}, nil
	}
	handle, notices, err := h.presence.Connect(presence.Identity{
		Room: state.Room.Alias, ClientID: clientID, ParticipantID: state.Session.ParticipantID,
		DisplayName: state.Session.DisplayName, Revision: state.Document.Revision, HTTP: httpMode,
	}, presenceRules(state), time.Now())
	for _, notice := range notices {
		h.hub.Publish(state.Room.Alias, notice)
	}
	if err != nil {
		return presence.Handle{}, fmt.Errorf("attach stream presence: %w", err)
	}
	h.hub.Notify(state.Room.Alias)
	return handle, nil
}

func (h *roomHTTP) detachStream(ctx context.Context, actor collaboration.Actor, handle presence.Handle, clientID string, through int64) {
	if notice, ok := h.presence.Disconnect(handle); ok {
		h.hub.Publish(actor.Alias, notice)
	}
	// A replacement connection supersedes a disconnect from the old stream.
	if handle.Generation != 0 && !h.presence.Replaced(handle) {
		boundaryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamPollInterval)
		defer cancel()
		h.service.DisconnectHistory(boundaryCtx, actor, clientID, through)
	}
}

type streamWatch struct {
	observations *streamMetrics
	started      time.Time
	actor        collaboration.Actor
	clientID     string
	subscription *realtime.Subscription
	handle       presence.Handle
	heartbeat    time.Duration
	commands     <-chan socketCommand
	respond      func(socketCommand) bool
}

type streamWriter interface {
	send(context.Context, string, string, any) bool
	heartbeat(context.Context) bool
}

func (h *roomHTTP) runEvents(ctx context.Context, stream streamWriter, watch streamWatch, page collaboration.SyncPage) int64 {
	poll := time.NewTicker(streamPollInterval)
	defer poll.Stop()
	nextHeartbeat := time.Now().Add(watch.heartbeat)
	replayThrough := page.HeadEventSeq
	replaying := watch.observations != nil && len(page.Events) != 0
	for {
		if replaying && page.NextEventSeq >= replayThrough {
			watch.observations.replay.observe(watch.started)
			replaying = false
		}
		if watch.handle.Generation != 0 && !h.presence.Current(watch.handle) {
			return page.HeadRevision
		}
		var notice presence.Notice
		if !page.HasMore {
			var ok bool
			notice, ok = h.waitForStream(ctx, stream, watch, poll.C, &nextHeartbeat)
			if !ok {
				return page.HeadRevision
			}
		}
		next, err := h.service.Edits().Sync(ctx, watch.actor, watch.clientID, page.NextEventSeq, collaboration.MaxSyncPage)
		if err != nil {
			if errors.Is(err, collaboration.ErrUpgradeRequired) {
				stream.send(ctx, "client.upgrade_required", "", map[string]string{"type": "client.upgrade_required"})
			} else if errors.Is(err, access.ErrRoomClosed) {
				stream.send(ctx, "access.closed", "", presence.Notice{ProtocolVersion: 1, Type: "access.closed", Payload: struct{}{}})
			}
			return page.HeadRevision
		}
		if !sendPage(ctx, stream, next) || (notice.Type != "" && !stream.send(ctx, notice.Type, "", notice)) {
			return page.HeadRevision
		}
		page = next
	}
}

func (h *roomHTTP) waitForStream(ctx context.Context, stream streamWriter, watch streamWatch, poll <-chan time.Time, nextHeartbeat *time.Time) (presence.Notice, bool) {
	switch {
	case ctx.Err() != nil:
		return presence.Notice{}, false
	case watch.handle.Generation != 0 && !h.presence.Current(watch.handle):
		return presence.Notice{}, false
	}
	select {
	case <-ctx.Done():
		return presence.Notice{}, false
	case <-h.service.StreamsDone():
		return presence.Notice{}, false
	case command := <-watch.commands:
		if watch.handle.Generation != 0 && !h.presence.Current(watch.handle) {
			return presence.Notice{}, false
		}
		return presence.Notice{}, watch.respond(command)
	case notice := <-watch.subscription.Notices:
		return notice, true
	case <-watch.subscription.Wake:
		return presence.Notice{}, true
	case now := <-poll:
		h.sweepPresence(watch.actor.Alias, now)
		if now.Before(*nextHeartbeat) {
			return presence.Notice{}, true
		}
		*nextHeartbeat = now.Add(watch.heartbeat)
		return presence.Notice{}, stream.heartbeat(ctx)
	}
}

func sendPage(ctx context.Context, stream streamWriter, page collaboration.SyncPage) bool {
	for _, event := range page.Events {
		if !stream.send(ctx, event.Type, strconv.FormatInt(event.EventSeq, 10), event) {
			return false
		}
	}
	return true
}

func (s eventStream) heartbeat(_ context.Context) bool { return s.write(": heartbeat\n\n") }

func (s eventStream) send(_ context.Context, kind, id string, value any) bool {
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
