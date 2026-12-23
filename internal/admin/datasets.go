package admin

import (
	"context"
	"fmt"
	"io"

	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) ListFiles(ctx context.Context, owner storage.FileOwner) ([]storage.FileInfo, error) {
	items, err := s.repo.ListFiles(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	return items, nil
}

func (s *Service) PutFile(ctx context.Context, owner storage.FileOwner, name string, src io.Reader, version string) (storage.FileInfo, error) {
	info, err := s.repo.PutFile(ctx, owner, name, src, version)
	if err != nil {
		return info, fmt.Errorf("put file: %w", err)
	}
	return info, nil
}

func (s *Service) GetFile(ctx context.Context, owner storage.FileOwner, name string) (storage.FileInfo, []byte, error) {
	info, body, err := s.repo.GetFile(ctx, owner, name)
	if err != nil {
		return info, nil, fmt.Errorf("get file: %w", err)
	}
	return info, body, nil
}

func (s *Service) DeleteFile(ctx context.Context, owner storage.FileOwner, name, version string) error {
	if err := s.repo.DeleteFile(ctx, owner, name, version); err != nil {
		return fmt.Errorf("delete file: %w", err)
	}
	return nil
}
