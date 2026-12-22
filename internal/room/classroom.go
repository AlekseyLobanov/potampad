package room

import (
	"context"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) ReviewerMetadata(ctx context.Context, actor collaboration.Actor) (storage.RoomMetadata, error) {
	result, err := s.repo.ReviewerMetadata(ctx, actor)
	if err != nil {
		return storage.RoomMetadata{}, fmt.Errorf("read private metadata: %w", err)
	}
	return result, nil
}

func (s *Service) PatchReviewerMetadata(ctx context.Context, actor collaboration.Actor, in storage.MetadataPatch) (storage.RoomMetadata, error) {
	result, err := s.repo.PatchReviewerMetadata(ctx, actor, in)
	if err != nil {
		return storage.RoomMetadata{}, fmt.Errorf("patch private metadata: %w", err)
	}
	return result, nil
}
