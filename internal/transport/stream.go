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
	"go.uber.org/zap"
)

const (
	streamPollInterval = time.Second
	streamWriteTimeout = 5 * time.Second
)

type eventStream struct {
	response http.ResponseWriter
	control  *http.ResponseController
	logger   *zap.Logger
	traffic  *trafficObservations
}

func newEventStream(response gin.ResponseWriter, logger *zap.Logger) eventStream {
	writer := http.ResponseWriter(response)
	// Gin's Flush discards errors. Writes still go through Gin so it commits its headers.
	if wrapper, ok := writer.(interface{ Unwrap() http.ResponseWriter }); ok {
		writer = wrapper.Unwrap()
	}
	return eventStream{response: response, control: http.NewResponseController(writer), logger: logger}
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
	unlock := h.presenceNames.lock(actor.Alias)
	state, ok := h.readAccount(c)
	if !ok {
		unlock()
		return
	}
	handle, err := h.connectPresence(c.Request.Context(), state, clientID, true, requestLog(c))
	unlock()
	if err != nil {
		presenceError(c, err)
		return
	}
	observations := h.metrics.stream(transportSSE, len(first.Events) != 0, started)
	through := first.HeadRevision
	logger := requestLog(c).Named("sse").With(zap.String("room_id", state.Room.ID), zap.String("client_id", clientID))
	defer func() { h.detachStream(c.Request.Context(), actor, handle, clientID, through, logger) }()
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", noStore)
	c.Header("X-Accel-Buffering", "no")
	stream := newEventStream(c.Writer, logger)
	stream.traffic = h.metrics.openTraffic(c, networkSSE, http.StatusOK)
	defer stream.traffic.close()
	if !stream.write("bootstrap", ": connected\n\n") || !sendPage(c.Request.Context(), stream, first) {
		return
	}
	watch := streamWatch{
		actor: actor, clientID: clientID, subscription: subscription, handle: handle, protocol: first.ProtocolVersion,
		heartbeat:    state.Policy.Presence.HeartbeatInterval,
		observations: observations, started: started, logger: logger,
	}
	through = h.runEvents(c.Request.Context(), stream, watch, first)
}

func (h *roomHTTP) connectPresence(ctx context.Context, state storage.RoomAccess, clientID string, httpMode bool, logger *zap.Logger) (presence.Handle, error) {
	if state.Room.Status != access.OpenStatus {
		return presence.Handle{}, nil
	}
	identity := presenceIdentity(state, clientID)
	identity.HTTP = httpMode
	now := time.Now()
	handle, notices, err := h.presence.Connect(identity, presenceRules(state), now)
	for _, notice := range notices {
		h.publishPresenceObservation(ctx, state.Room.Alias, notice, now, logger)
	}
	if err != nil {
		return presence.Handle{}, fmt.Errorf("attach stream presence: %w", err)
	}
	h.hub.Notify(state.Room.Alias)
	return handle, nil
}

func (h *roomHTTP) detachStream(ctx context.Context, actor collaboration.Actor, handle presence.Handle, clientID string, through int64, logger *zap.Logger) {
	observedAt := time.Now()
	if notice, ok := h.presence.Disconnect(handle); ok {
		h.hub.Publish(actor.Alias, notice)
		observationCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamPollInterval)
		defer cancel()
		h.observeConnection(observationCtx, actor.Alias, clientID, false, observedAt, logger)
	}
	// A replacement connection supersedes a disconnect from the old stream.
	if handle.Generation != 0 && !h.presence.Replaced(handle) {
		boundaryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamPollInterval)
		defer cancel()
		if err := h.service.DisconnectHistory(boundaryCtx, actor, clientID, through); err != nil {
			logStreamFailure(logger, "seal_history", err)
		}
	}
}

type streamWatch struct {
	protocol     int
	observations *streamMetrics
	started      time.Time
	logger       *zap.Logger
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
	trackRecovery := page.TrackConnection && watch.handle.Generation != 0
	for {
		if replaying && page.NextEventSeq >= replayThrough {
			watch.observations.replay.observe(watch.started)
			replaying = false
		}
		observedAt := time.Now()
		if watch.handle.Generation != 0 && !h.presence.Current(watch.handle) {
			return page.HeadRevision
		}
		var notice presence.Notice
		if !page.HasMore {
			if trackRecovery {
				h.observeConnection(ctx, watch.actor.Alias, watch.clientID, true, observedAt, watch.logger)
				trackRecovery = false
			}
			var ok bool
			notice, ok = h.waitForStream(ctx, stream, watch, poll.C, &nextHeartbeat)
			if !ok {
				return page.HeadRevision
			}
		}
		next, err := h.service.Edits().Sync(ctx, watch.actor, watch.clientID, page.NextEventSeq, collaboration.MaxSyncPage)
		if err != nil {
			sendStreamSyncErrorVersion(ctx, stream, watch.logger, err, watch.protocol)
			return page.HeadRevision
		}
		if watch.protocol == collaboration.ClassroomProtocol {
			notice.ProtocolVersion = watch.protocol
		}
		if !sendPage(ctx, stream, next) || (notice.Type != "" && !stream.send(ctx, notice.Type, "", notice)) {
			return page.HeadRevision
		}
		page = next
	}
}

func sendStreamSyncErrorVersion(ctx context.Context, stream streamWriter, logger *zap.Logger, err error, version int) {
	switch {
	case errors.Is(err, access.ErrSessionRequired) && version == collaboration.ClassroomProtocol:
		stream.send(ctx, "access.revoked", "", presence.Notice{ProtocolVersion: version, Type: "access.revoked", Payload: struct{}{}})
	case errors.Is(err, collaboration.ErrUpgradeRequired):
		stream.send(ctx, "client.upgrade_required", "", map[string]string{"type": "client.upgrade_required"})
	case errors.Is(err, access.ErrRoomClosed):
		stream.send(ctx, "access.closed", "", presence.Notice{ProtocolVersion: 1, Type: "access.closed", Payload: struct{}{}})
	default:
		if status, _, _ := roomOutcome(err); status >= http.StatusInternalServerError && ctx.Err() == nil {
			logStreamFailure(logger, "sync", err)
		}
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
		h.sweepPresence(ctx, watch.actor.Alias, now, watch.logger)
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

func (s eventStream) heartbeat(_ context.Context) bool {
	return s.write("heartbeat", ": heartbeat\n\n")
}

func (s eventStream) send(_ context.Context, kind, id string, value any) bool {
	data, err := json.Marshal(value)
	if err != nil {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, "encode", err)
		return false
	}
	line := fmt.Sprintf("event: %s\ndata: %s\n\n", kind, data)
	if id != "" {
		line = "id: " + id + "\n" + line
	}
	return s.write("send", line)
}

func (s eventStream) write(stage, value string) (written bool) {
	if err := s.control.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, stage, err)
		return false
	}
	// The deadline bounds this write and flush, not idle time or the HTTP
	// server's final chunk when an otherwise idle stream ends.
	defer func() {
		if err := s.control.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			s.traffic.failure(err)
			logStreamIOFailure(s.logger, stage, err)
			written = false
		}
	}()
	n, err := fmt.Fprint(s.response, value)
	if err != nil {
		if s.traffic != nil {
			s.traffic.sent.Add(uint64(max(n, 0)))
		}
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, stage, err)
		return false
	}
	s.traffic.send(n)
	if err := s.control.Flush(); err != nil {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, stage, err)
		return false
	}
	return true
}
