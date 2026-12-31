//go:build ignore

// Run from the backend root with go run ./scripts/simulate-users.go -help.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	historyexport "github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
)

const requestTimeout = 15 * time.Second

type profile struct {
	name         string
	edit, review time.Duration
}

var profiles = []profile{
	{"interview", 900 * time.Millisecond, 20 * time.Second},
	{"refactor", 300 * time.Millisecond, 12 * time.Second},
	{"review", 2 * time.Second, 5 * time.Second},
}

type config struct {
	base, transport, scenario, metrics, output string
	rooms, reviewers                           int
	seed                                       uint64
	duration, sampleEvery                      time.Duration
	maxP95                                     time.Duration
}

type measurements struct {
	mu      sync.Mutex
	samples map[string][]float64
	counts  map[string]int
}

func (m *measurements) observe(name string, start time.Time) {
	m.record(name, time.Since(start))
}

func (m *measurements) record(name string, elapsed time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples[name] = append(m.samples[name], elapsed.Seconds()*1000)
}

func (m *measurements) count(name string, n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[name] += n
}

type latency struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	P99   float64 `json:"p99_ms"`
	Max   float64 `json:"max_ms"`
}

func summarize(samples []float64) latency {
	slices.Sort(samples)
	at := func(q float64) float64 {
		return samples[int(math.Ceil(q*float64(len(samples))))-1]
	}
	return latency{len(samples), at(.50), at(.95), at(.99), at(1)}
}

type metricSample struct {
	At     time.Time          `json:"at"`
	Phase  string             `json:"phase,omitempty"`
	Values map[string]float64 `json:"values,omitempty"`
	Error  string             `json:"error,omitempty"`
}

type report struct {
	Started, ActiveStarted, SchedulingEnds, ActiveFinished, Finished time.Time
	Transport, Scenario                                              string
	Rooms, Reviewers                                                 int
	DurationSeconds                                                  float64
	Seed                                                             uint64
	Counts                                                           map[string]int
	Latency                                                          map[string]latency
	BackendMetrics                                                   []metricSample `json:",omitempty"`
	Errors                                                           []string
}

type runner struct {
	config
	http  *http.Client
	stats measurements
}

type apiError struct {
	Status  int
	Details struct{ Status int } `json:"details"`
	Code    string               `json:"code"`
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d (%s)", e.Status, e.Code) }

func (r *runner) request(ctx context.Context, method, address, token string, body any) (*http.Request, error) {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Origin", r.base)
		req.Header.Set("X-PotamPad-CSRF", "1")
	}
	return req, nil
}

func badResponse(res *http.Response) error {
	reply := struct {
		Error apiError `json:"error"`
	}{}
	_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&reply)
	reply.Error.Status = res.StatusCode
	return &reply.Error
}

func endJSON(decoder *json.Decoder) error {
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after JSON response")
	}
	return nil
}

func (r *runner) call(ctx context.Context, operation, method, address, token string, body, result any, expected int) error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := r.request(ctx, method, address, token, body)
	if err != nil {
		return err
	}
	res, err := r.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	defer res.Body.Close()
	if res.StatusCode != expected {
		err = badResponse(res)
	} else {
		switch decode := result.(type) {
		case nil:
		case func(*json.Decoder) error:
			err = decode(json.NewDecoder(res.Body))
		default:
			decoder := json.NewDecoder(res.Body)
			if err = decoder.Decode(result); err == nil {
				err = endJSON(decoder)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return fmt.Errorf("%s: read response: %w", operation, err)
	}
	r.stats.observe(operation, start)
	return nil
}

type entry struct {
	Room    struct{ Alias string }       `json:"room"`
	Session struct{ Token, Role string } `json:"session"`
	Secret  string                       `json:"reviewer_secret"`
}

type confirmation struct {
	canonical collaboration.Receipt
	receipt   collaboration.Receipt
	appliedAt time.Time
}

type actor struct {
	id, token, role string

	mu      sync.Mutex
	doc     collaboration.Document
	edit    confirmation
	changed chan struct{}

	ws       *websocket.Conn
	stop     context.CancelFunc
	done     chan struct{}
	sequence int64
	accepted int64
}

func (a *actor) state() (collaboration.Document, confirmation, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.doc, a.edit, a.changed
}

func (a *actor) accept(raw []byte) error {
	var frame struct {
		collaboration.Event
		Error     *apiError `json:"error"`
		RequestID string    `json:"request_id"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return err
	}
	if frame.Error != nil {
		frame.Error.Status = frame.Error.Details.Status
		return frame.Error
	}
	if frame.Type == "access.closed" || frame.Type == "client.upgrade_required" {
		return fmt.Errorf("stream event %s", frame.Type)
	}
	if frame.Type == "edit.receipt" {
		var receipt collaboration.Receipt
		if err := json.Unmarshal(frame.Payload, &receipt); err != nil {
			return fmt.Errorf("decode edit receipt: %w", err)
		}
		if frame.RequestID == "" || frame.RequestID != receipt.BatchID || receipt.ClientID != a.id {
			return errors.New("invalid WebSocket edit receipt")
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.edit.receipt = receipt
		a.notifyLocked()
		return nil
	}
	if frame.EventSeq == 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if frame.EventSeq != a.doc.EventSeq+1 {
		return fmt.Errorf("event sequence jumped from %d to %d", a.doc.EventSeq, frame.EventSeq)
	}
	if frame.Type == "edit.accepted" {
		var edit collaboration.CanonicalEdit
		if err := json.Unmarshal(frame.Payload, &edit); err != nil {
			return err
		}
		if edit.BaseRevision != a.doc.Revision || edit.LastRevision != edit.BaseRevision+int64(len(edit.Updates)) {
			return errors.New("invalid canonical revision")
		}
		for _, update := range edit.Updates {
			applied, err := changeset.Apply(a.doc.Text, update.Changes)
			if err != nil {
				return err
			}
			a.doc.Text = applied.Text
		}
		a.doc.Revision = edit.LastRevision
		if edit.ClientID == a.id {
			a.edit.canonical = collaboration.Receipt{
				BatchID: edit.BatchID, ClientID: edit.ClientID, BaseRevision: edit.BaseRevision,
				LastRevision: edit.LastRevision, EventSeq: frame.EventSeq,
			}
			a.edit.appliedAt = time.Now()
		}
	}
	a.doc.EventSeq = frame.EventSeq
	a.notifyLocked()
	return nil
}

func (a *actor) notifyLocked() {
	close(a.changed)
	a.changed = make(chan struct{})
}

type session struct {
	path   string
	actors []*actor
}

func (r *runner) prepare(ctx context.Context) (session, error) {
	api := r.base + "/api/v1/rooms"
	var creator entry
	body := map[string]string{"session_mode": "bearer", "display_name": "Reviewer 1", "language": "python"}
	if err := r.call(ctx, "room_create", "POST", api, "", body, &creator, 201); err != nil {
		return session{}, err
	}
	s := session{path: api + "/" + url.PathEscape(creator.Room.Alias)}
	s.actors = append(s.actors, &actor{token: creator.Session.Token, role: "reviewer"})
	for i := 0; i < r.reviewers; i++ {
		var joined entry
		operation, route, role := "candidate_join", "/join", "candidate"
		body = map[string]string{"session_mode": "bearer", "display_name": "Candidate"}
		if i > 0 {
			operation, route, role = "reviewer_join", "/reviewer", "reviewer"
			body["display_name"] = fmt.Sprintf("Reviewer %d", i+1)
			body["secret"] = creator.Secret
		}
		if err := r.call(ctx, operation, "POST", s.path+route, "", body, &joined, 200); err != nil {
			return s, err
		}
		if (joined.Session.Role == "reviewer") != (role == "reviewer") || joined.Session.Token == "" {
			return s, fmt.Errorf("unexpected session for %s", role)
		}
		s.actors = append(s.actors, &actor{token: joined.Session.Token, role: role})
	}
	return s, nil
}

func (r *runner) bootstrap(ctx context.Context, path string, a *actor) error {
	var snapshot struct {
		ClientID string                 `json:"client_id"`
		Revision int64                  `json:"initial_revision"`
		EventSeq int64                  `json:"initial_event_seq"`
		Document collaboration.Document `json:"document"`
	}
	if err := r.call(ctx, "bootstrap", "POST", path+"/clients", a.token, nil, &snapshot, 201); err != nil {
		return err
	}
	a.id, a.doc = snapshot.ClientID, snapshot.Document
	a.doc.Revision, a.doc.EventSeq = snapshot.Revision, snapshot.EventSeq
	a.changed = make(chan struct{})
	return nil
}

func (r *runner) connect(ctx context.Context, fail context.CancelCauseFunc, path string, a *actor) error {
	start := time.Now()
	doc, _, _ := a.state()
	query := "?client_id=" + url.QueryEscape(a.id) + "&after_event_seq=" + strconv.FormatInt(doc.EventSeq, 10)
	streamCtx, stop := context.WithCancel(ctx)
	var read func() error
	var closeStream func()
	if r.transport == "ws" {
		handshake, cancel := context.WithTimeout(ctx, requestTimeout)
		conn, _, err := websocket.Dial(handshake, "ws"+strings.TrimPrefix(path, "http")+"/ws"+query, &websocket.DialOptions{
			HTTPClient: r.http, HTTPHeader: http.Header{"Authorization": {"Bearer " + a.token}, "Origin": {r.base}},
		})
		cancel()
		if err != nil {
			stop()
			return fmt.Errorf("open WS: %w", err)
		}
		conn.SetReadLimit(4 << 20)
		a.ws = conn
		closeStream = func() { _ = conn.CloseNow() }
		read = func() error {
			_, raw, err := conn.Read(streamCtx)
			if err != nil {
				return err
			}
			return a.accept(raw)
		}
	} else {
		req, err := r.request(streamCtx, "GET", path+"/events"+query, a.token, nil)
		if err != nil {
			stop()
			return err
		}
		// Stop only the handshake on timeout, leaving a successful SSE body open.
		timerDone := make(chan struct{})
		timer := time.AfterFunc(requestTimeout, func() { stop(); close(timerDone) })
		res, err := r.http.Do(req)
		if !timer.Stop() {
			<-timerDone
		}
		if err != nil {
			stop()
			return fmt.Errorf("open SSE: %w", err)
		}
		if res.StatusCode != 200 {
			stop()
			defer res.Body.Close()
			return fmt.Errorf("open SSE: HTTP %d", res.StatusCode)
		}
		closeStream = func() { _ = res.Body.Close() }
		scanner := bufio.NewScanner(res.Body)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		read = func() error {
			for scanner.Scan() {
				if raw, ok := bytes.CutPrefix(scanner.Bytes(), []byte("data: ")); ok {
					return a.accept(raw)
				}
			}
			if err := scanner.Err(); err != nil {
				return err
			}
			return io.EOF
		}
	}
	a.stop, a.done = stop, make(chan struct{})
	go func() {
		defer close(a.done)
		defer closeStream()
		for {
			if err := read(); err != nil {
				if streamCtx.Err() == nil {
					fail(fmt.Errorf("%s stream: %w", a.role, err))
				}
				return
			}
		}
	}()
	r.stats.observe("stream_connect", start)
	return nil
}

func (a *actor) disconnect() {
	if a.stop != nil {
		a.stop()
		<-a.done
		a.stop = nil
	}
}

func wait(ctx context.Context, until time.Time) error {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return context.Cause(ctx)
	}
}

func await(ctx context.Context, a *actor, ready func(collaboration.Document, confirmation) bool) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	for {
		doc, batch, changed := a.state()
		if ready(doc, batch) {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-changed:
		}
	}
}

func sendWS(ctx context.Context, a *actor, command, id string, body any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return wsjson.Write(ctx, a.ws, map[string]any{"type": command, "request_id": id, "payload": body})
}

// All generated text is ASCII, so byte offsets are also UTF-16 offsets.
func replacement(length, from, to int, text string) json.RawMessage {
	parts := make([]any, 0, 3)
	if from > 0 {
		parts = append(parts, from)
	}
	section := []any{to - from}
	if text != "" {
		for _, line := range strings.Split(text, "\n") {
			section = append(section, line)
		}
	}
	parts = append(parts, section)
	if to < length {
		parts = append(parts, length-to)
	}
	raw, _ := json.Marshal(parts)
	return raw
}

const (
	searchExample     = "def search(items, target):\n    for index, item in enumerate(items):\n        if item == target:\n            return index\n    return -1\n\n"
	normalizeExample  = "def normalize_name(value):\n    return ' '.join(value.lower().split())\n\n"
	evenCountTemplate = "def %s(values):\n    if not values:\n        return 0\n    return len([n for n in values if n %% 2 == 0])\n\n"
)

func edits(text string, p profile, role string, step int, rng *rand.Rand) []collaboration.Edit {
	length := len(text)
	one := func(from, to int, insert string, kind string) []collaboration.Edit {
		return []collaboration.Edit{{Changes: replacement(length, from, to, insert), InputKind: kind}}
	}
	if role == "reviewer" {
		return one(0, 0, "# review: check the empty input case\n", "typing")
	}
	if length > 48*1024 {
		end := strings.LastIndexByte(text[:length/2], '\n') + 1
		if end > 0 {
			return one(0, end, "", "typing")
		}
	}
	var line string
	switch p.name {
	case "refactor":
		if step%16 == 0 {
			var fixture strings.Builder
			if step == 0 {
				fmt.Fprintf(&fixture, evenCountTemplate, "count_even")
			}
			for i := range 12 {
				fmt.Fprintf(&fixture, evenCountTemplate, fmt.Sprintf("count_even_%d_%d", step, i))
			}
			return one(length, length, fixture.String(), "paste")
		}
		before := "len([n for n in values if n % 2 == 0])"
		if from := strings.Index(text, before); step%4 == 0 && from >= 0 {
			return one(from, from+len(before), "sum(n % 2 == 0 for n in values)", "typing")
		}
		line = fmt.Sprintf("case_%d = count_even([0, 1, %d])\n", step, rng.IntN(10))
	case "review":
		if step == 0 {
			return one(length, length, normalizeExample, "paste")
		}
		line = fmt.Sprintf("assert normalize_name('  Name   %d ') == 'name %d'\n", step, step)
	default:
		if step == 0 {
			return one(length, length, searchExample, "paste")
		}
		line = fmt.Sprintf("case_%d = search([1, 2, 3], %d)\n", step, rng.IntN(10))
	}
	var batch []collaboration.Edit
	for _, chunk := range []string{line[:4], line[4:16], line[16:]} {
		batch = append(batch, collaboration.Edit{Changes: replacement(length, length, length, chunk), InputKind: "typing"})
		length += len(chunk)
	}
	return batch
}

func (r *runner) push(ctx context.Context, path string, a *actor, p profile, step int, rng *rand.Rand) error {
	doc, _, _ := a.state()
	id := uuid.NewString()
	updates := edits(doc.Text, p, a.role, step, rng)
	body := collaboration.BatchRequest{ProtocolVersion: 1, BatchID: id, ClientID: a.id, BaseRevision: doc.Revision, Updates: updates}
	start := time.Now()
	var receipt collaboration.Receipt
	var err error
	if r.transport == "sse" {
		err = r.call(ctx, "http_push", "POST", path+"/updates", a.token, body, &receipt, 200)
	} else {
		err = sendWS(ctx, a, "edit.push", id, body)
	}
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	var committed confirmation
	if err := await(ctx, a, func(_ collaboration.Document, event confirmation) bool {
		if event.canonical.BatchID != id || (r.transport == "ws" && event.receipt.BatchID != id) {
			return false
		}
		committed = event
		return true
	}); err != nil {
		return fmt.Errorf("wait for edit receipt and canonical echo: %w", err)
	}
	if r.transport == "ws" {
		receipt = committed.receipt
	}
	canonical := committed.canonical
	canonical.OriginalBaseRevision = body.BaseRevision
	if receipt != canonical {
		return errors.New("edit receipt disagrees with the canonical event")
	}
	a.accepted += int64(len(updates))
	r.stats.record(p.name+"/"+a.role+"/echo", committed.appliedAt.Sub(start))
	r.stats.count(p.name+"/"+a.role+"/updates", len(updates))
	return nil
}

func (r *runner) cursor(ctx context.Context, path string, a *actor) error {
	doc, _, _ := a.state()
	a.sequence++
	body := presence.Update{ClientID: a.id, Revision: doc.Revision, Sequence: a.sequence, Selections: []presence.Selection{{}}, Primary: 0}
	if r.transport == "sse" {
		return r.call(ctx, "http_presence", "POST", path+"/presence", a.token, body, nil, 204)
	}
	return sendWS(ctx, a, "presence.update", uuid.NewString(), body)
}

func (r *runner) readHistory(ctx context.Context, path string, a *actor, rng *rand.Rand) error {
	doc, _, _ := a.state()
	const pageSize = 20
	after := max(0, doc.Revision-pageSize)
	if after > 0 && rng.IntN(2) == 0 {
		after = rng.Int64N(after)
	}
	query := fmt.Sprintf("/history/revisions?limit=%d&through_event_seq=%d&after_revision=%d", pageSize, doc.EventSeq, after)
	var page history.RevisionsPage
	if err := r.call(ctx, "history", "GET", path+query, a.token, nil, &page, 200); err != nil {
		return err
	}
	last := min(doc.Revision, after+pageSize)
	if page.ThroughEventSeq != doc.EventSeq || page.NextAfterRevision != last ||
		page.HasMore != (last < doc.Revision) || int64(len(page.Revisions)) != last-after {
		return errors.New("history page disagrees with the requested cut")
	}
	for i, revision := range page.Revisions {
		if revision.Number != after+int64(i)+1 || revision.EventSeq < 1 || revision.EventSeq > doc.EventSeq {
			return errors.New("history page contains an invalid revision")
		}
	}
	return nil
}

func expectJSON(decoder *json.Decoder, delimiter json.Delim) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != delimiter {
		return fmt.Errorf("expected JSON delimiter %q", delimiter)
	}
	return nil
}

func checkExport(decoder *json.Decoder) error {
	if err := expectJSON(decoder, '{'); err != nil {
		return err
	}
	var (
		format              string
		version             int
		cut                 historyexport.Boundary
		document            historyexport.Document
		seq                 int64
		hasFinal, hasEvents bool
	)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		switch key {
		case "format":
			err = decoder.Decode(&format)
		case "format_version":
			err = decoder.Decode(&version)
		case "cut":
			err = decoder.Decode(&cut)
		case "final_document":
			err = decoder.Decode(&document)
			hasFinal = true
		case "participants", "events", "groups":
			err = readExportItems(decoder, key == "events", &seq)
			hasEvents = hasEvents || key == "events"
		default:
			var skip json.RawMessage
			err = decoder.Decode(&skip)
		}
		if err != nil {
			return err
		}
	}
	if err := expectJSON(decoder, '}'); err != nil {
		return err
	}
	if format != "potampad-history" || (version != 1 && version != historyexport.FormatVersion) || !hasFinal || !hasEvents ||
		cut.EventSeq < 1 || cut.EventSeq != seq || cut.Revision != document.Revision {
		return errors.New("invalid history export cut")
	}
	return endJSON(decoder)
}

func readExportItems(decoder *json.Decoder, checkEvents bool, seq *int64) error {
	if err := expectJSON(decoder, '['); err != nil {
		return err
	}
	for decoder.More() {
		if checkEvents {
			var event struct{ Seq int64 }
			if err := decoder.Decode(&event); err != nil {
				return err
			}
			if event.Seq != *seq+1 {
				return errors.New("non-contiguous export event sequence")
			}
			*seq = event.Seq
		} else {
			var skip json.RawMessage
			if err := decoder.Decode(&skip); err != nil {
				return err
			}
		}
	}
	return expectJSON(decoder, ']')
}

func (r *runner) reconnect(ctx context.Context, fail context.CancelCauseFunc, path string, a, candidate *actor) error {
	a.disconnect()
	cursor, _, _ := a.state()
	if err := wait(ctx, time.Now().Add(time.Second)); err != nil {
		return err
	}
	if err := await(ctx, candidate, func(doc collaboration.Document, _ confirmation) bool {
		return doc.Revision > cursor.Revision
	}); err != nil {
		return fmt.Errorf("wait for a candidate edit during the reviewer disconnect: %w", err)
	}
	start := time.Now()
	if err := r.connect(ctx, fail, path, a); err != nil {
		return err
	}
	var head collaboration.Document
	if err := r.call(ctx, "reconnect_head", "GET", path+"/document", a.token, nil, &head, 200); err != nil {
		return err
	}
	if err := await(ctx, a, func(doc collaboration.Document, _ confirmation) bool { return doc.EventSeq >= head.EventSeq }); err != nil {
		return fmt.Errorf("reconnect catch-up: %w", err)
	}
	r.stats.observe("reconnect_catchup", start)
	r.stats.count("planned_reconnects", 1)
	return nil
}

func (r *runner) play(ctx context.Context, fail context.CancelCauseFunc, s session, a *actor, p profile, start time.Time, seed uint64, number int) error {
	rng := rand.New(rand.NewPCG(seed, uint64(number)+1))
	end := start.Add(r.duration)
	at := start.Add(time.Duration(rng.IntN(200)) * time.Millisecond)
	period := p.edit
	if a.role == "reviewer" {
		period = p.review
		at = start.Add(time.Duration(rng.Int64N(int64(min(period, r.duration/2)))))
	}
	cursorDue := start
	var reconnectAt time.Time
	if p.name == "review" && number == 0 {
		jitter := time.Duration(rng.Int64N(int64(min(2*time.Second, r.duration/6))))
		reconnectAt = start.Add(r.duration/3 + jitter)
	}
	step := 0
	for at.Before(end) || !reconnectAt.IsZero() {
		if !reconnectAt.IsZero() && !at.Before(reconnectAt) {
			if err := wait(ctx, reconnectAt); err != nil {
				return err
			}
			if !time.Now().Before(end) {
				return errors.New("scheduled reconnect missed the workload window")
			}
			if err := r.reconnect(ctx, fail, s.path, a, s.actors[1]); err != nil {
				return err
			}
			reconnectAt = time.Time{}
			continue
		}
		if err := wait(ctx, at); err != nil {
			return err
		}
		if time.Now().After(at.Add(period)) || !time.Now().Before(end) {
			r.stats.count(p.name+"/"+a.role+"/missed_actions", 1)
			at = at.Add(period)
			continue
		}
		if time.Now().After(cursorDue) {
			if err := r.cursor(ctx, s.path, a); err != nil {
				return fmt.Errorf("presence: %w", err)
			}
			cursorDue = time.Now().Add(4 * time.Second)
		}
		if a.role == "candidate" {
			if err := r.push(ctx, s.path, a, p, step, rng); err != nil {
				return err
			}
			// Pause after bursts to model reading and thinking.
			if step%8 == 7 {
				at = at.Add(3 * period)
			}
		} else {
			if err := r.readHistory(ctx, s.path, a, rng); err != nil {
				return err
			}
			if p.name == "refactor" && step%3 == 0 {
				if err := r.push(ctx, s.path, a, p, step, rng); err != nil {
					return err
				}
			}
			if p.name == "review" && step%3 == 0 {
				if err := r.call(ctx, "export", "GET", s.path+"/history/export", a.token, nil, checkExport, 200); err != nil {
					return err
				}
			}
		}
		step++
		jitter := time.Duration(rng.Int64N(int64(period)/2)) - period/4
		at = at.Add(period + jitter)
	}
	return nil
}

func (r *runner) runRoom(parent context.Context, s session, p profile, seed uint64, closeDelay time.Duration, ready, drained func() time.Time) error {
	ctx, fail := context.WithCancelCause(parent)
	defer fail(nil)
	var setupErr error
	for _, a := range s.actors {
		if setupErr = r.bootstrap(ctx, s.path, a); setupErr != nil {
			break
		}
		if setupErr = r.connect(ctx, fail, s.path, a); setupErr != nil {
			break
		}
	}
	defer func() {
		for _, a := range s.actors {
			a.disconnect()
		}
	}()
	start := ready()
	if setupErr != nil {
		drained()
		return setupErr
	}
	var group sync.WaitGroup
	for i, a := range s.actors {
		group.Go(func() {
			if err := r.play(ctx, fail, s, a, p, start, seed, i); err != nil {
				fail(fmt.Errorf("%s %d: %w", a.role, i, err))
			}
		})
	}
	group.Wait()
	err := wait(ctx, start.Add(r.duration))
	closeAt := drained().Add(closeDelay)
	if err != nil {
		return err
	}
	if err := wait(ctx, closeAt); err != nil {
		return err
	}
	if s.actors[1].accepted == 0 {
		return errors.New("candidate produced no accepted updates")
	}
	var head collaboration.Document
	reviewer := s.actors[0]
	if err := r.call(ctx, "document", "GET", s.path+"/document", reviewer.token, nil, &head, 200); err != nil {
		return err
	}
	var total int64
	for _, a := range s.actors {
		total += a.accepted
		if err := await(ctx, a, func(doc collaboration.Document, _ confirmation) bool { return doc.EventSeq >= head.EventSeq }); err != nil {
			return fmt.Errorf("%s convergence: %w", a.role, err)
		}
		doc, _, _ := a.state()
		if doc.EventSeq != head.EventSeq || doc.Revision != head.Revision || doc.Text != head.Text {
			return fmt.Errorf("%s diverged from document head", a.role)
		}
		a.disconnect()
	}
	if head.Revision != total {
		return fmt.Errorf("head revision %d, accepted updates %d", head.Revision, total)
	}
	var closed struct {
		Status   string
		Revision int64 `json:"final_revision"`
	}
	if err := r.call(ctx, "close", "POST", s.path+"/close", reviewer.token, nil, &closed, 200); err != nil {
		return err
	}
	if closed.Status != "closed" || closed.Revision != head.Revision {
		return errors.New("invalid close result")
	}
	r.stats.count("rooms_verified", 1)
	return nil
}

func (r *runner) scrape(ctx context.Context) metricSample {
	sample := metricSample{At: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", r.metrics, nil)
	if err != nil {
		sample.Error = err.Error()
		return sample
	}
	res, err := r.http.Do(req)
	if err != nil {
		sample.Error = err.Error()
		return sample
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		sample.Error = fmt.Sprintf("metrics HTTP %d", res.StatusCode)
		return sample
	}
	sample.Values = make(map[string]float64)
	scanner := bufio.NewScanner(res.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "potampad_") {
			continue
		}
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err == nil && !math.IsNaN(number) && !math.IsInf(number, 0) {
			sample.Values[name] = number
		}
	}
	if err := scanner.Err(); err != nil {
		sample.Error = err.Error()
	} else if len(sample.Values) == 0 {
		sample.Error = "no PotamPad metric samples"
	}
	return sample
}

func (r *runner) run(ctx context.Context) report {
	result := report{
		Started: time.Now().UTC(), Transport: r.transport, Scenario: r.scenario,
		Rooms: r.rooms, Reviewers: r.reviewers, Seed: r.seed, DurationSeconds: r.duration.Seconds(),
	}
	var metricDone chan []metricSample
	var stopMetrics context.CancelFunc
	var boundaries []metricSample
	scrapeBoundary := func(phase string) {
		if r.metrics != "" && ctx.Err() == nil {
			sample := r.scrape(ctx)
			sample.Phase = phase
			boundaries = append(boundaries, sample)
		}
	}
	if r.metrics != "" {
		metricsCtx, stop := context.WithCancel(ctx)
		stopMetrics = stop
		metricDone = make(chan []metricSample, 1)
		first := r.scrape(ctx)
		go func() {
			samples := []metricSample{first}
			ticker := time.NewTicker(r.sampleEvery)
			defer ticker.Stop()
			for {
				select {
				case <-metricsCtx.Done():
					metricDone <- samples
					return
				case <-ticker.C:
					sample := r.scrape(metricsCtx)
					if metricsCtx.Err() == nil {
						samples = append(samples, sample)
					}
				}
			}
		}()
	}

	rooms := make([]session, 0, r.rooms)
	// The API allows 30 reviewer exchanges per address in its one-minute window.
	// Use at most 28 per group and let the existing window expire between groups.
	groupSize := 28 / (r.reviewers - 1)
	for i := 0; i < r.rooms; i++ {
		if i > 0 && i%groupSize == 0 {
			fmt.Fprintf(os.Stderr, "Prepared %d/%d rooms. Waiting for the reviewer admission window.\n", i, r.rooms)
			if err := wait(ctx, time.Now().Add(61*time.Second)); err != nil {
				result.Errors = append(result.Errors, err.Error())
				break
			}
		}
		s, err := r.prepare(ctx)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("prepare room %d: %s", i+1, err))
			break
		}
		rooms = append(rooms, s)
		r.stats.count("rooms_prepared", 1)
	}
	if len(rooms) == r.rooms {
		fmt.Fprintf(os.Stderr, "Prepared %d rooms. Connecting %d participants.\n", r.rooms, r.rooms*(r.reviewers+1))
		errs := make([]error, len(rooms))
		var group, connected, active sync.WaitGroup
		connected.Add(len(rooms))
		active.Add(len(rooms))
		release := make(chan struct{})
		verify := make(chan struct{})
		var verificationStarted time.Time
		ready := func() time.Time {
			connected.Done()
			<-release
			return result.ActiveStarted
		}
		drained := func() time.Time {
			active.Done()
			<-verify
			return verificationStarted
		}
		for i, s := range rooms {
			p := profiles[i%len(profiles)]
			for _, candidate := range profiles {
				if r.scenario == candidate.name {
					p = candidate
				}
			}
			group.Go(func() {
				errs[i] = r.runRoom(ctx, s, p, r.seed+uint64(i), time.Duration(i)*100*time.Millisecond, ready, drained)
			})
		}
		connected.Wait()
		scrapeBoundary("before_workload")
		result.ActiveStarted = time.Now().UTC()
		result.SchedulingEnds = result.ActiveStarted.Add(r.duration)
		close(release)
		active.Wait()
		result.ActiveFinished = time.Now().UTC()
		scrapeBoundary("after_workload")
		verificationStarted = time.Now()
		close(verify)
		group.Wait()
		for i, err := range errs {
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("room %d (%s): %s", i+1, rooms[i].path[strings.LastIndexByte(rooms[i].path, '/')+1:], err))
			}
		}
	}

	if metricDone != nil {
		stopMetrics()
		result.BackendMetrics = <-metricDone
		if ctx.Err() == nil {
			result.BackendMetrics = append(result.BackendMetrics, r.scrape(ctx))
		}
		result.BackendMetrics = append(result.BackendMetrics, boundaries...)
		slices.SortFunc(result.BackendMetrics, func(a, b metricSample) int { return a.At.Compare(b.At) })
		for _, sample := range result.BackendMetrics {
			if sample.Error != "" {
				r.stats.count("metric_scrape_errors", 1)
			}
		}
		if r.stats.counts["metric_scrape_errors"] > 0 {
			result.Errors = append(result.Errors, "backend metric scrape failed; see BackendMetrics")
		}
	}
	result.Counts = r.stats.counts
	result.Latency = make(map[string]latency)
	for name, samples := range r.stats.samples {
		summary := summarize(samples)
		result.Latency[name] = summary
		if r.maxP95 > 0 && strings.HasSuffix(name, "/candidate/echo") && summary.P95 > float64(r.maxP95)/float64(time.Millisecond) {
			result.Errors = append(result.Errors, fmt.Sprintf("%s p95 %.2f ms exceeds %s", name, summary.P95, r.maxP95))
		}
	}
	result.Finished = time.Now().UTC()
	return result
}

func origin(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func parseFlags() (config, error) {
	var c config
	flag.StringVar(&c.base, "base-url", "", "public origin of the disposable load-test server")
	flag.StringVar(&c.transport, "transport", "ws", "ws or sse (POST+SSE)")
	flag.StringVar(&c.scenario, "scenario", "mix", "mix, interview, refactor or review")
	flag.IntVar(&c.rooms, "rooms", 1, "number of concurrently active rooms (1–100)")
	flag.IntVar(&c.reviewers, "reviewers", 2, "reviewers in each room (2 or 3), plus one candidate")
	flag.Uint64Var(&c.seed, "seed", 1, "seed for workload timing and edits")
	flag.DurationVar(&c.duration, "duration", 60*time.Second, "schedule duration per room, after setup (at least 3s)")
	flag.DurationVar(&c.maxP95, "max-echo-p95", 0, "fail if candidate echo p95 in any profile exceeds this duration (0 disables)")
	flag.StringVar(&c.metrics, "metrics-url", "", "optional full URL of the backend's Prometheus endpoint")
	flag.DurationVar(&c.sampleEvery, "sample-every", 5*time.Second, "backend metrics scrape interval")
	flag.StringVar(&c.output, "output", "-", "JSON report file, or - for stdout")
	flag.Parse()
	c.base = strings.TrimRight(c.base, "/")
	if !origin(c.base) {
		return c, errors.New("set -base-url to the HTTP(S) origin of the test server")
	}
	if c.metrics != "" {
		u, err := url.Parse(c.metrics)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || !origin(u.Scheme+"://"+u.Host) {
			return c, errors.New("-metrics-url must be a full HTTP(S) URL without credentials or query parameters")
		}
	}
	if c.transport != "ws" && c.transport != "sse" {
		return c, errors.New("-transport must be ws or sse")
	}
	if c.scenario != "mix" && !slices.ContainsFunc(profiles, func(p profile) bool { return p.name == c.scenario }) {
		return c, errors.New("-scenario must be mix, interview, refactor or review")
	}
	if c.rooms < 1 || c.rooms > 100 || c.reviewers < 2 || c.reviewers > 3 || c.duration < 3*time.Second ||
		c.sampleEvery < time.Second || c.maxP95 < 0 {
		return c, errors.New("invalid room count, reviewer count or time interval")
	}
	return c, nil
}

func main() {
	c, err := parseFlags()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	output := os.Stdout
	if c.output != "-" {
		output, err = os.OpenFile(c.output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = requestTimeout
	transport.MaxIdleConnsPerHost = 64
	r := runner{config: c, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, stats: measurements{samples: make(map[string][]float64), counts: make(map[string]int)}}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	result := r.run(ctx)
	cancel()
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(result)
	if output != os.Stdout {
		err = errors.Join(err, output.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(result.Errors) != 0 {
		for _, failure := range result.Errors {
			fmt.Fprintln(os.Stderr, failure)
		}
		os.Exit(1)
	}
}
