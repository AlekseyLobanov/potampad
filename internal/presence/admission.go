package presence

import (
	"strings"
	"time"
)

// HoldEdit reserves a participant's place independently of the connection
// generation. Disconnect and expiry can remove a client while a commit is
// underway, but cannot give its place to another participant until it finishes.
func (s *Service) HoldEdit(identity Identity, policy Policy, handle Handle, now time.Time) (func(bool, time.Time) []Notice, error) {
	identity.ClientID = strings.ToLower(identity.ClientID)
	room, participant := identity.Room, identity.ParticipantID
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.rooms[room][identity.ClientID]
	if handle.Generation != 0 && (entry == nil || entry.generation != handle.Generation) {
		return nil, ErrExpired
	}
	if !s.canActivate(room, participant, policy.MaxParticipants, now) {
		return nil, ErrFull
	}

	holds := s.holds[room]
	if holds == nil {
		holds = make(map[string]int)
		s.holds[room] = holds
	}
	holds[participant]++
	return func(committed bool, finished time.Time) []Notice {
		s.mu.Lock()
		defer s.mu.Unlock()
		defer s.releaseEdit(room, participant)
		if !committed {
			return nil
		}
		return s.keepWriter(identity, policy, handle, finished)
	}, nil
}

func (s *Service) releaseEdit(room, participant string) {
	holds := s.holds[room]
	holds[participant]--
	if holds[participant] == 0 {
		delete(holds, participant)
	}
	if len(holds) == 0 {
		delete(s.holds, room)
	}
}

func (s *Service) keepWriter(identity Identity, policy Policy, handle Handle, now time.Time) []Notice {
	entry := s.rooms[identity.Room][identity.ClientID]
	if handle.Generation != 0 && (entry == nil || entry.generation != handle.Generation) {
		return nil
	}
	if entry != nil && live(entry, now) && (entry.generation != 0 || entry.pollingID != "") {
		return nil
	}
	if entry != nil {
		identity.HTTP = entry.http
	}
	// This participant still holds a place, including after its old TTL.
	_, notices, _ := s.connect(identity, policy, now, false)
	return notices
}
