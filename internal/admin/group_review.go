package admin

import "github.com/AlekseyLobanov/potampad/internal/storage"

// GroupReviewRepository supplies the repository for the independent review routes.
// Transport authenticates admin requests separately from link credentials.
func (s *Service) GroupReviewRepository() *storage.Rooms { return s.repo }
