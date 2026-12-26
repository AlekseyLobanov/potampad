package room

import (
	"context"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) TaskPreview(ctx context.Context, alias, token, grant string) (storage.TaskPreview, error) {
	normalized, err := s.generator.Normalize(alias)
	if err != nil {
		return storage.TaskPreview{}, fmt.Errorf("normalize task preview alias: %w", err)
	}
	if grant != "" && !access.ValidReviewerSecret(grant) {
		return storage.TaskPreview{}, access.ErrInvalidReviewer
	}
	result, err := s.repo.TaskPreview(ctx, normalized, token, grant)
	if err != nil {
		return storage.TaskPreview{}, fmt.Errorf("read task preview: %w", err)
	}
	return result, nil
}

func (s *Service) TaskPreviewFile(ctx context.Context, alias, token, grant, name, version, digest string) (storage.RoomFileInfo, []byte, error) {
	normalized, err := s.generator.Normalize(alias)
	if err != nil {
		return storage.RoomFileInfo{}, nil, fmt.Errorf("normalize task preview alias: %w", err)
	}
	if grant != "" && !access.ValidReviewerSecret(grant) {
		return storage.RoomFileInfo{}, nil, access.ErrInvalidReviewer
	}
	info, body, err := s.repo.TaskPreviewFile(ctx, normalized, token, grant, name, version, digest)
	if err != nil {
		return storage.RoomFileInfo{}, nil, fmt.Errorf("read preview file: %w", err)
	}
	return info, body, nil
}

func (s *Service) ReviewerTaskBlocks(ctx context.Context, alias, token string) (storage.TaskBlocks, error) {
	result, err := s.repo.ReviewerTaskBlocks(ctx, alias, token)
	if err != nil {
		return storage.TaskBlocks{}, fmt.Errorf("read reviewer task blocks: %w", err)
	}
	return result, nil
}
