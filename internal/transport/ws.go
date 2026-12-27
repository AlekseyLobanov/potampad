package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	socketEnvelopeBytes = 4096
	maxSocketRequestID  = 128
	socketCommandQueue  = 8
)

type socketCommand struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Payload   json.RawMessage `json:"payload"`
}

type socketStream struct {
	conn    *websocket.Conn
	logger  *zap.Logger
	traffic *trafficObservations
}

func (s socketStream) send(ctx context.Context, _, _ string, value any) bool {
	raw, err := json.Marshal(value)
	if err != nil {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, "encode", err)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, streamWriteTimeout)
	defer cancel()
	if err := s.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, "write", err)
		return false
	}
	s.traffic.send(len(raw))
	return true
}

func (s socketStream) heartbeat(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, streamWriteTimeout)
	defer cancel()
	if err := s.conn.Ping(ctx); err != nil {
		s.traffic.failure(err)
		logStreamIOFailure(s.logger, "heartbeat", err)
		return false
	}
	return true
}

func (h *roomHTTP) webSocket(c *gin.Context) {
	started := time.Now()
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	credential := readCredential(c)
	origin := c.GetHeader("Origin")
	if (!credential.bearer || origin != "") && !sameOrigin(origin, h.origin) {
		writeAPIError(c, http.StatusForbidden, "invalid_origin", "Origin does not match the public URL")
		return
	}
	after, err := strconv.ParseInt(c.Query("after_event_seq"), 10, 64)
	if err != nil {
		roomError(c, collaboration.ErrInvalidCursor)
		return
	}
	roomName, clientID := actor.Alias, c.Query("client_id")
	subscription := h.hub.Subscribe(roomName)
	defer subscription.Close()
	first, err := h.service.Edits().Sync(c.Request.Context(), actor, clientID, after, collaboration.MaxSyncPage)
	if err != nil {
		roomError(c, err)
		return
	}
	names := h.presenceNames.forRoom(roomName)
	nameEpoch := names.epoch.Load()
	account, ok := h.readAccount(c)
	if !ok {
		return
	}
	options := &websocket.AcceptOptions{}
	if origin != "" {
		acceptedOrigin, _ := url.Parse(origin)
		options.OriginPatterns = []string{acceptedOrigin.Host}
	}
	logger := requestLog(c).Named("ws").With(zap.String("room_id", account.Room.ID), zap.String("client_id", clientID))
	conn, err := websocket.Accept(c.Writer, c.Request, options)
	if err != nil {
		fields := append(logging.FailureFields(err), zap.String("stage", "upgrade"), zap.Int("status", c.Writer.Status()))
		logger.Warn("WebSocket upgrade failed", fields...)
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	conn.SetReadLimit(int64(account.Policy.Sync.MaxBatchBytes) + socketEnvelopeBytes)
	stream := socketStream{conn: conn, logger: logger, traffic: h.metrics.openTraffic(c, networkWS, http.StatusSwitchingProtocols)}
	defer stream.traffic.close()
	names.Lock()
	if names.epoch.Load() != nameEpoch {
		current, err := h.service.Account(ctx, roomName, credential.raw)
		if err != nil {
			names.Unlock()
			status, code, message := roomOutcome(err)
			sendSocketError(ctx, stream, "", status, code, message)
			return
		}
		account.Session.DisplayName = current.Session.DisplayName
		account.Document.EventSeq = current.Document.EventSeq
	}
	handle, err := h.connectPresence(ctx, account, clientID, false, logger)
	names.Unlock()
	if err != nil {
		sendSocketError(ctx, stream, "", http.StatusTooManyRequests, "room_full", "Room participant limit reached")
		return
	}
	observations := h.metrics.stream(transportWS, false, started)
	through := first.HeadRevision
	defer func() { h.detachStream(ctx, actor, handle, clientID, through, logger) }()
	commands, readerDone := readSocket(ctx, cancel, stream)
	defer func() {
		cancel()
		<-readerDone
	}()
	if !sendPage(ctx, stream, first) {
		return
	}
	watch := streamWatch{
		actor: actor, clientID: clientID, subscription: subscription, handle: handle, protocol: first.ProtocolVersion,
		heartbeat: account.Policy.Presence.HeartbeatInterval, commands: commands,
		observations: observations, started: started, logger: logger,
		respond: func(command socketCommand) bool {
			return h.respondSocket(ctx, stream, actor, clientID, handle, account, command)
		},
	}
	through = h.runEvents(ctx, stream, watch, first)
}

func readSocket(ctx context.Context, cancel context.CancelFunc, stream socketStream) (<-chan socketCommand, <-chan struct{}) {
	commands := make(chan socketCommand, socketCommandQueue)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			kind, data, err := stream.conn.Read(ctx)
			if err != nil {
				if ctx.Err() == nil {
					status := websocket.CloseStatus(err)
					if status != websocket.StatusNormalClosure && status != websocket.StatusGoingAway {
						stream.traffic.failure(err)
					}
					logSocketReadFailure(stream.logger, err)
				}
				return
			}
			stream.traffic.receive(len(data))
			if kind != websocket.MessageText {
				stream.logger.Debug("WebSocket stream interrupted", zap.String("stage", "read"), zap.String("reason", "non_text_message"))
				return
			}
			var cmd socketCommand
			if !decodeCommand(data, &cmd) || len(cmd.RequestID) > maxSocketRequestID {
				cmd = socketCommand{}
			}
			select {
			case commands <- cmd:
			case <-ctx.Done():
				return
			default:
				stream.logger.Warn("WebSocket stream interrupted", zap.String("stage", "read"), zap.String("reason", "command_queue_full"))
				return
			}
		}
	}()
	return commands, done
}

func logSocketReadFailure(logger *zap.Logger, err error) {
	status := websocket.CloseStatus(err)
	if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway {
		return
	}
	if status == -1 {
		logStreamIOFailure(logger, "read", err)
		return
	}
	logger.Warn("WebSocket stream interrupted", zap.String("stage", "read"), zap.Int("close_status", int(status)))
}

func decodeCommand(raw []byte, target any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return false
	}
	var extra any
	return errors.Is(decoder.Decode(&extra), io.EOF)
}

func (h *roomHTTP) respondSocket(ctx context.Context, stream socketStream, actor collaboration.Actor, clientID string, handle presence.Handle, account storage.RoomAccess, cmd socketCommand) bool {
	if cmd.RequestID == "" {
		return sendSocketError(ctx, stream, "", http.StatusBadRequest, invalidRequestCode, "Expected a WebSocket command and request_id")
	}
	switch cmd.Type {
	case "edit.push":
		return h.socketPush(ctx, stream, actor, clientID, handle, account, cmd)
	case "presence.update":
		return h.socketPresence(ctx, stream, actor, clientID, handle, cmd)
	default:
		return sendSocketError(ctx, stream, cmd.RequestID, http.StatusBadRequest, invalidRequestCode, "Unknown WebSocket command")
	}
}

func (h *roomHTTP) socketPush(ctx context.Context, stream socketStream, actor collaboration.Actor, clientID string, handle presence.Handle, account storage.RoomAccess, cmd socketCommand) bool {
	if len(cmd.Payload) > account.Policy.Sync.MaxBatchBytes {
		h.metrics.rejectBatch(transportWS, "batch_too_large")
		return sendSocketError(ctx, stream, cmd.RequestID, http.StatusRequestEntityTooLarge, "batch_too_large", "Batch exceeds room policy")
	}
	var req collaboration.BatchRequest
	if !decodeCommand(cmd.Payload, &req) {
		h.metrics.rejectBatch(transportWS, invalidRequestCode)
		return sendSocketError(ctx, stream, cmd.RequestID, http.StatusBadRequest, invalidRequestCode, "Invalid edit batch")
	}
	if req.ClientID != clientID {
		h.metrics.rejectBatch(transportWS, "client_forbidden")
		return sendSocketRoomError(ctx, stream, cmd.RequestID, access.ErrClientForbidden)
	}
	started := time.Now()
	result, err := h.service.Edits().PushBatchResult(ctx, actor, req, h.admitEdit(account, clientID, handle))
	h.metrics.batch(transportWS, started, result, err)
	if err != nil {
		return sendSocketRoomError(ctx, stream, cmd.RequestID, err)
	}
	h.hub.Notify(actor.Alias)
	return stream.send(ctx, "", "", gin.H{"type": "edit.receipt", "request_id": cmd.RequestID, "payload": result.Receipt})
}

func (h *roomHTTP) socketPresence(ctx context.Context, stream socketStream, actor collaboration.Actor, clientID string, handle presence.Handle, cmd socketCommand) bool {
	var update presence.Update
	if !decodeCommand(cmd.Payload, &update) {
		return sendSocketError(ctx, stream, cmd.RequestID, http.StatusBadRequest, invalidRequestCode, "Invalid presence update")
	}
	if update.ClientID != clientID {
		return sendSocketRoomError(ctx, stream, cmd.RequestID, access.ErrClientForbidden)
	}
	doc, err := h.service.Edits().Document(ctx, actor)
	if err != nil {
		return sendSocketRoomError(ctx, stream, cmd.RequestID, err)
	}
	now := time.Now()
	h.sweepPresence(ctx, actor.Alias, now, stream.logger)
	notice, err := h.presence.Update(handle, update, doc.Revision, doc.Text, now)
	if err != nil {
		status, code, message := presenceOutcome(err)
		return sendSocketError(ctx, stream, cmd.RequestID, status, code, message)
	}
	if notice.Type != "" {
		h.hub.Publish(actor.Alias, notice)
	}
	return true
}

func sendSocketRoomError(ctx context.Context, stream socketStream, requestID string, err error) bool {
	status, code, message := roomOutcome(err)
	if status >= http.StatusInternalServerError && ctx.Err() == nil {
		fields := append(logging.FailureFields(err), zap.String("stage", "command"), zap.Int("status", status), zap.String("code", code))
		stream.logger.Error("WebSocket command failed", fields...)
	}
	return sendSocketError(ctx, stream, requestID, status, code, message)
}

func sendSocketError(ctx context.Context, stream socketStream, requestID string, status int, code, message string) bool {
	if requestID == "" {
		requestID = rand.Text()
	}
	return stream.send(ctx, "", "", errorEnvelope{
		Error:     apiError{Code: code, Message: message, Details: map[string]any{"status": status}},
		RequestID: requestID,
	})
}
