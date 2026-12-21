package presence

// Rename applies the committed display name to existing clients, including
// streams that can resume after expiry with their current generation.
func (s *Service) Rename(room, participant, name string, eventSeq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, client := range s.rooms[room] {
		if client.entry.ParticipantID == participant && eventSeq > client.entry.DisplayNameEventSeq {
			client.entry.DisplayName = name
			client.entry.DisplayNameEventSeq = eventSeq
		}
	}
}
