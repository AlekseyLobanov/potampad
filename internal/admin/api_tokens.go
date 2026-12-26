package admin

import (
	"context"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) CreateAPIToken(ctx context.Context, label string, expiry *time.Time, now time.Time) (storage.APIToken, string, error) {
	token, secret, err := s.repo.CreateAPIToken(ctx, label, expiry, now)
	if err != nil {
		return storage.APIToken{}, "", fmt.Errorf("create API token: %w", err)
	}
	return token, secret, nil
}

func (s *Service) ListAPITokens(ctx context.Context, cursor string, limit int) ([]storage.APIToken, error) {
	tokens, err := s.repo.ListAPITokens(ctx, cursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list API tokens: %w", err)
	}
	return tokens, nil
}

func (s *Service) ChangeAPIToken(ctx context.Context, id string, disabled *bool, now time.Time) error {
	if err := s.repo.ChangeAPIToken(ctx, id, disabled, now); err != nil {
		return fmt.Errorf("change API token: %w", err)
	}
	return nil
}

func (s *Service) AuthenticateAPI(ctx context.Context, raw string, now time.Time) (storage.Principal, error) {
	p, err := s.repo.AuthenticateAPI(ctx, raw, now)
	if err != nil {
		return storage.Principal{}, fmt.Errorf("authenticate API token: %w", err)
	}
	return p, nil
}

func (s *Service) ManagementReviewerLink(ctx context.Context, id string, p storage.Principal, raw string, now time.Time) (string, string, error) {
	secret, url, err := s.repo.ManagementReviewerLink(ctx, id, p, raw, now)
	if err != nil {
		return "", "", fmt.Errorf("create management reviewer link: %w", err)
	}
	return secret, url, nil
}

func (s *Service) ExportAsPrincipal(ctx context.Context, id string, principal storage.Principal, raw string, now time.Time) (export.Cut, error) {
	cut, err := s.repo.ReadExportAsPrincipal(ctx, id, principal, raw, now)
	if err != nil {
		return export.Cut{}, fmt.Errorf("export management room: %w", err)
	}
	return cut, nil
}
