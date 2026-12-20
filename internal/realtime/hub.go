package realtime

import (
	"sync"

	"github.com/AlekseyLobanov/potampad/internal/presence"
)

const noticeCapacity = 64

type Hub struct {
	mu    sync.Mutex
	rooms map[string]map[*Subscription]struct{}
}

type Subscription struct {
	Wake    <-chan struct{}
	Notices <-chan presence.Notice
	hub     *Hub
	room    string
	wake    chan struct{}
	notices chan presence.Notice
}

func NewHub() *Hub {
	return &Hub{rooms: make(map[string]map[*Subscription]struct{})}
}

func (h *Hub) Subscribe(room string) *Subscription {
	wake := make(chan struct{}, 1)
	notices := make(chan presence.Notice, noticeCapacity)
	s := &Subscription{Wake: wake, Notices: notices, hub: h, room: room, wake: wake, notices: notices}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[room] == nil {
		h.rooms[room] = make(map[*Subscription]struct{})
	}
	h.rooms[room][s] = struct{}{}
	return s
}

func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	peers := s.hub.rooms[s.room]
	delete(peers, s)
	if len(peers) == 0 {
		delete(s.hub.rooms, s.room)
	}
}

func (h *Hub) Notify(room string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.rooms[room] {
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) Publish(room string, notice presence.Notice) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.rooms[room] {
		select {
		case sub.notices <- notice:
			continue
		default:
		}
		select {
		case <-sub.notices:
		default:
		}
		sub.notices <- notice
	}
}

// Counts reports aggregate room and subscription counts.
func (h *Hub) Counts() (rooms, subscriptions int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, peers := range h.rooms {
		subscriptions += len(peers)
	}
	return len(h.rooms), subscriptions
}
