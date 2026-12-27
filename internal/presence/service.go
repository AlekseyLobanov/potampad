package presence

import (
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

var (
	ErrExpired = errors.New("presence connection expired")
	ErrInvalid = errors.New("invalid presence update")
	ErrFull    = errors.New("room presence is full")
)

const (
	updated = "presence.updated"
	joined  = "presence.joined"
	left    = "presence.left"

	maxPresenceSequence = 1<<53 - 1
)

type Selection struct {
	Anchor int `json:"anchor"`
	Head   int `json:"head"`
}

type Update struct {
	ClientID     string      `json:"client_id"`
	Sequence     int64       `json:"presence_seq"`
	Revision     int64       `json:"revision"`
	Selections   []Selection `json:"selections"`
	Primary      int         `json:"primary"`
	CursorIdleMS int64       `json:"cursor_idle_ms,omitempty"`
}

type Entry struct {
	ParticipantID       string `json:"participant_id"`
	DisplayName         string `json:"display_name"`
	DisplayNameEventSeq int64  `json:"display_name_event_seq,omitempty"`
	Client              Update `json:"client"`
}

type Snapshot struct {
	ParticipantCount int     `json:"participant_count"`
	Clients          []Entry `json:"clients"`
}

type Notice struct {
	ProtocolVersion int    `json:"protocol_version"`
	Type            string `json:"type"`
	Payload         any    `json:"payload"`
}

type Policy struct {
	MaxParticipants, MaxSelections, MaxDocumentBytes int
	UpdateInterval, TTL                              time.Duration
}

type Identity struct {
	Room, ClientID, ParticipantID, DisplayName string
	Revision, EventSeq                         int64
	HTTP                                       bool
}

type Handle struct {
	room, client string
	Generation   uint64
}

type client struct {
	entry       Entry
	policy      Policy
	generation  uint64
	http        bool
	pollingID   string
	sequence    int64
	updated     bool
	active      bool
	lastPublish time.Time
	expires     time.Time
}

type Service struct {
	mu         sync.Mutex
	rooms      map[string]map[string]*client
	holds      map[string]map[string]int
	generation uint64
}

func NewService() *Service {
	return &Service{rooms: make(map[string]map[string]*client), holds: make(map[string]map[string]int)}
}

func (s *Service) Connect(identity Identity, policy Policy, now time.Time) (Handle, []Notice, error) {
	identity.ClientID = strings.ToLower(identity.ClientID)
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, notices, err := s.connect(identity, policy, now, false)
	if err != nil {
		return Handle{}, notices, err
	}
	s.generation++
	entry.generation = s.generation
	entry.pollingID = ""
	return Handle{room: identity.Room, client: identity.ClientID, Generation: s.generation}, notices, nil
}

func (s *Service) RegisterPolling(identity Identity, policy Policy, now time.Time) (string, []Notice, error) {
	identity.ClientID = strings.ToLower(identity.ClientID)
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, notices, err := s.connect(identity, policy, now, true)
	if err != nil {
		return "", notices, err
	}
	if entry.pollingID == "" {
		entry.pollingID = rand.Text()
	}
	return entry.pollingID, notices, nil
}

// connect is called with the service locked. Streams can replace polling, while
// repeating a live polling registration returns the original generation.
func (s *Service) connect(identity Identity, policy Policy, now time.Time, polling bool) (*client, []Notice, error) {
	notices := s.expireRoom(identity.Room, now)
	clients := s.rooms[identity.Room]
	existing := clients[identity.ClientID]
	if polling && existing != nil {
		if existing.pollingID != "" {
			return existing, notices, nil
		}
		if existing.generation != 0 {
			return nil, notices, ErrExpired
		}
	}
	if !s.canActivate(identity.Room, identity.ParticipantID, policy.MaxParticipants, now) {
		return nil, notices, ErrFull
	}
	if clients == nil {
		clients = make(map[string]*client)
		s.rooms[identity.Room] = clients
	}
	if existing == nil {
		existing = &client{entry: Entry{
			ParticipantID: identity.ParticipantID, DisplayName: identity.DisplayName,
			DisplayNameEventSeq: identity.EventSeq,
			Client:              Update{ClientID: identity.ClientID, Revision: identity.Revision, Selections: []Selection{}},
		}}
		clients[identity.ClientID] = existing
	}
	if !existing.active {
		notices = append(notices, Notice{ProtocolVersion: 1, Type: joined, Payload: existing.entry})
	}
	existing.active = true
	existing.policy = policy
	existing.http = identity.HTTP
	existing.expires = now.Add(policy.TTL)
	return existing, notices, nil
}

func (s *Service) Current(handle Handle) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.rooms[handle.room][handle.client]
	return entry != nil && entry.generation == handle.Generation
}

func (s *Service) Replaced(handle Handle) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.rooms[handle.room][handle.client]
	return entry != nil && entry.generation != handle.Generation
}

func (s *Service) Disconnect(handle Handle) (Notice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.rooms[handle.room]
	entry := clients[handle.client]
	if entry == nil || handle.Generation != entry.generation {
		return Notice{}, false
	}
	delete(clients, handle.client)
	if len(clients) == 0 {
		delete(s.rooms, handle.room)
	}
	return leave(entry.entry), entry.active
}

func (s *Service) Update(handle Handle, update Update, currentRevision int64, document string, now time.Time) (Notice, error) {
	update.ClientID = strings.ToLower(update.ClientID)
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.rooms[handle.room]
	entry := clients[handle.client]
	if entry == nil || handle.Generation != entry.generation {
		return Notice{}, ErrExpired
	}
	return s.refresh(handle.room, entry, update, currentRevision, document, now)
}

func (s *Service) UpdateHTTP(room string, update Update, revision int64, document string, now time.Time) (Notice, error) {
	update.ClientID = strings.ToLower(update.ClientID)
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.rooms[room]
	entry := clients[update.ClientID]
	if entry == nil || !entry.http || entry.pollingID != "" {
		return Notice{}, ErrExpired
	}
	return s.refresh(room, entry, update, revision, document, now)
}

func (s *Service) UpdatePolling(room, pollingID string, update Update, revision int64, document string, now time.Time) (Notice, error) {
	update.ClientID = strings.ToLower(update.ClientID)
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.rooms[room]
	entry := clients[update.ClientID]
	if entry == nil || pollingID == "" || entry.pollingID != pollingID || !live(entry, now) {
		return Notice{}, ErrExpired
	}
	return s.refresh(room, entry, update, revision, document, now)
}

func (s *Service) refresh(room string, entry *client, update Update, revision int64, document string, now time.Time) (Notice, error) {
	if update.Sequence > maxPresenceSequence || update.CursorIdleMS < 0 || update.CursorIdleMS > maxPresenceSequence ||
		!validUpdate(update, entry.entry.Client.ClientID, revision, document, entry.policy) {
		return Notice{}, ErrInvalid
	}
	if entry.updated && update.Sequence <= entry.sequence {
		return Notice{}, nil
	}
	if !live(entry, now) && !s.canActivate(room, entry.entry.ParticipantID, entry.policy.MaxParticipants, now) {
		return Notice{}, ErrFull
	}
	entry.sequence = update.Sequence
	entry.expires = now.Add(entry.policy.TTL)
	if entry.active && entry.updated && now.Sub(entry.lastPublish) < entry.policy.UpdateInterval {
		return Notice{}, nil
	}
	entry.active, entry.updated = true, true
	entry.lastPublish = now
	update.Selections = slices.Clone(update.Selections)
	if update.Selections == nil {
		update.Selections = []Selection{}
	}
	entry.entry.Client = update
	return Notice{ProtocolVersion: 1, Type: updated, Payload: entry.entry}, nil
}

func validUpdate(u Update, clientID string, revision int64, document string, policy Policy) bool {
	if u.ClientID != clientID || u.Sequence < 0 || u.Revision < 0 || u.Revision > revision ||
		len(u.Selections) > policy.MaxSelections || u.Primary < 0 || (u.Primary > 0 && u.Primary >= len(u.Selections)) {
		return false
	}
	const positionsPerSelection = 2
	offsets := make([]int, 0, len(u.Selections)*positionsPerSelection)
	for _, selection := range u.Selections {
		if selection.Anchor < 0 || selection.Head < 0 ||
			max(selection.Anchor, selection.Head) > policy.MaxDocumentBytes {
			return false
		}
		offsets = append(offsets, selection.Anchor, selection.Head)
	}
	if revision != u.Revision || len(offsets) == 0 {
		return true
	}
	slices.Sort(offsets)
	offset := 0
	for _, r := range document {
		for len(offsets) > 0 && offsets[0] == offset {
			offsets = offsets[1:]
		}
		if len(offsets) == 0 {
			return true
		}
		offset += utf16.RuneLen(r)
		if offsets[0] < offset {
			return false
		}
	}
	return offsets[len(offsets)-1] == offset
}

func (s *Service) Snapshot(room string, now time.Time) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.rooms[room]
	result := Snapshot{Clients: make([]Entry, 0, len(clients))}
	people := make(map[string]struct{})
	for _, client := range clients {
		if live(client, now) {
			entry := client.entry
			if client.updated {
				entry.Client.CursorIdleMS = min(maxPresenceSequence, entry.Client.CursorIdleMS+max(0, now.Sub(client.lastPublish).Milliseconds()))
			}
			result.Clients = append(result.Clients, entry)
			people[client.entry.ParticipantID] = struct{}{}
		}
	}
	result.ParticipantCount = len(people)
	return result
}

func (s *Service) Sweep(room string, now time.Time) []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expireRoom(room, now)
}

// SweepAll releases expired polling registrations even in rooms with no traffic.
// Publish must not call back into Service. It runs under the lock so an expired
// registration's leave can be delivered before a subsequent join.
func (s *Service) SweepAll(now time.Time, publish func(string, Notice)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for room := range s.rooms {
		for _, notice := range s.expireRoom(room, now) {
			publish(room, notice)
		}
	}
}

func (s *Service) expireRoom(room string, now time.Time) []Notice {
	clients := s.rooms[room]
	var notices []Notice
	for id, client := range clients {
		if client.active && !live(client, now) {
			client.active = false
			notices = append(notices, leave(client.entry))
			if client.generation == 0 {
				delete(clients, id)
			}
		}
	}
	if len(clients) == 0 {
		delete(s.rooms, room)
	}
	return notices
}

func (s *Service) canActivate(room, participant string, limit int, now time.Time) bool {
	holds := s.holds[room]
	if holds[participant] != 0 {
		return true
	}
	active := make(map[string]struct{}, len(holds))
	for id := range holds {
		active[id] = struct{}{}
	}
	for _, client := range s.rooms[room] {
		if live(client, now) {
			if client.entry.ParticipantID == participant {
				return true
			}
			active[client.entry.ParticipantID] = struct{}{}
		}
	}
	return len(active) < limit
}

func live(c *client, now time.Time) bool {
	return c.active && now.Before(c.expires)
}

func leave(entry Entry) Notice {
	return Notice{
		ProtocolVersion: 1, Type: left,
		Payload: map[string]string{"participant_id": entry.ParticipantID, "client_id": entry.Client.ClientID},
	}
}

// Counts returns live participants (deduplicated per room) and clients without
// changing presence state or exposing identifiers.
func (s *Service) Counts(now time.Time) (participants, clients int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	people := make(map[string]struct{})
	for _, room := range s.rooms {
		clear(people)
		for _, client := range room {
			if live(client, now) {
				people[client.entry.ParticipantID] = struct{}{}
				clients++
			}
		}
		participants += len(people)
	}
	return participants, clients
}
