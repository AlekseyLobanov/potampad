package room

import (
	"context"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) RoomFiles(ctx context.Context, actor collaboration.Actor) ([]storage.RoomFileInfo, error) {
	items, err := s.repo.RoomFiles(ctx, actor)
	if err != nil {
		return nil, fmt.Errorf("read room files: %w", err)
	}
	return items, nil
}

func (s *Service) RoomFile(ctx context.Context, actor collaboration.Actor, name string) (storage.RoomFileInfo, []byte, error) {
	info, body, err := s.repo.RoomFile(ctx, actor, name)
	if err != nil {
		return info, nil, fmt.Errorf("read room file: %w", err)
	}
	return info, body, nil
}

func (s *Service) ExecutionPreparation(ctx context.Context, actor collaboration.Actor) (storage.ExecutionPreparation, error) {
	result, err := s.repo.ExecutionPreparation(ctx, actor)
	if err != nil {
		return result, fmt.Errorf("prepare execution: %w", err)
	}
	return result, nil
}
