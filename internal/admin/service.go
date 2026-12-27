// Package admin manages independent administrator sessions and room operations.
package admin

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

const (
	sessionTTL  = 15 * time.Minute
	maxSessions = 1024
	MaxPageSize = 100
)

var (
	ErrInvalidToken    = errors.New("invalid administrator token")
	ErrSessionRequired = errors.New("administrator session required")
	ErrRateLimited     = protection.ErrRateLimited
	ErrInvalidSettings = errors.New("invalid administrator settings")
)

type Config struct {
	Alias           config.Alias
	Runtime         *runtimeconfig.Provider
	Token           string
	ResolveSettings func(settings.Overrides) (config.EditableSettings, error)
}

type Session struct {
	ExpiresAt time.Time `json:"expires_at"`
}

type Service struct {
	alias    config.Alias
	runtime  *runtimeconfig.Provider
	repo     *storage.Rooms
	resolve  func(settings.Overrides) (config.EditableSettings, error)
	token    access.Digest
	enabled  bool
	mu       sync.Mutex
	sessions map[access.Digest]time.Time
	limiter  *protection.Limiter
}

func NewService(cfg Config, repo *storage.Rooms) *Service {
	return &Service{
		alias: cfg.Alias, runtime: cfg.Runtime, repo: repo, resolve: cfg.ResolveSettings, enabled: strings.TrimSpace(cfg.Token) != "",
		token: access.Hash(cfg.Token), sessions: make(map[access.Digest]time.Time),
		limiter: protection.NewLimiter(func() config.Protection {
			if cfg.Runtime != nil {
				return cfg.Runtime.Protection()
			}
			return config.DefaultProtection()
		}),
	}
}

func (s *Service) Login(token, address string, now time.Time) (Session, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return Session{}, "", ErrInvalidToken
	}
	if decision := s.limiter.Allow("admin_login", address, now); !decision.Allowed {
		return Session{}, "", fmt.Errorf("administrator login admission: %w", decision.Err())
	}
	digest := access.Hash(token)
	if subtle.ConstantTimeCompare(digest[:], s.token[:]) != 1 {
		return Session{}, "", ErrInvalidToken
	}
	for hash, expiry := range s.sessions {
		if !now.Before(expiry) {
			delete(s.sessions, hash)
		}
	}
	if len(s.sessions) >= maxSessions {
		retry := sessionTTL
		for _, expiry := range s.sessions {
			retry = min(retry, expiry.Sub(now))
		}
		return Session{}, "", protection.RateError{RetryAfter: retry}
	}
	raw := access.SessionToken()
	expiry := now.Add(sessionTTL)
	s.sessions[access.Hash(raw)] = expiry
	return Session{ExpiresAt: expiry}, raw, nil
}

func (s *Service) Session(token string, now time.Time) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	digest := access.Hash(token)
	expiry, ok := s.sessions[digest]
	if !ok || !now.Before(expiry) {
		delete(s.sessions, digest)
		return Session{}, ErrSessionRequired
	}
	return Session{ExpiresAt: expiry}, nil
}

func (s *Service) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, access.Hash(token))
}

type Settings struct {
	ActiveVersion          *int64            `json:"active_version,omitempty"`
	ActivationPending      bool              `json:"activation_pending,omitempty"`
	ProofOfWorkUnavailable string            `json:"proof_of_work_unavailable,omitempty"`
	Version                int64             `json:"version"`
	Values                 map[string]any    `json:"values"`
	Sources                map[string]string `json:"sources"`
	BaseValues             map[string]any    `json:"base_values"`
	BaseSources            map[string]string `json:"base_sources"`
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	defaults, err := s.repo.AdminDefaults(ctx)
	if err != nil {
		return Settings{}, fmt.Errorf("read administrator defaults: %w", err)
	}
	return s.project(defaults)
}

func (s *Service) PatchSettings(ctx context.Context, version int64, patch settings.Overrides) (Settings, error) {
	if version < 0 || patch == nil {
		return Settings{}, ErrInvalidSettings
	}
	defaults, err := s.repo.PatchAdminDefaults(ctx, version, patch, func(overrides settings.Overrides) error {
		if _, err := s.resolve(overrides); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSettings, err)
		}
		return nil
	})
	if err != nil {
		return Settings{}, fmt.Errorf("patch administrator defaults: %w", err)
	}
	if s.runtime != nil {
		_ = s.runtime.Refresh(ctx, "admin")
	}
	return s.project(defaults)
}

func (s *Service) project(defaults storage.AdminDefaults) (Settings, error) {
	result, err := s.resolve(defaults.Overrides)
	if err != nil {
		return Settings{}, err
	}
	base, err := s.resolve(nil)
	if err != nil {
		return Settings{}, fmt.Errorf("resolve inherited settings: %w", err)
	}
	var active *int64
	pending := false
	if s.runtime != nil {
		version := s.runtime.Current().Version
		active = &version
		pending = version < defaults.Version
	}
	return Settings{
		ActiveVersion: active, ActivationPending: pending, ProofOfWorkUnavailable: result.ProofOfWorkUnavailable,
		Version: defaults.Version, Values: editableValues(result), Sources: result.Sources,
		BaseValues: editableValues(base), BaseSources: base.Sources,
	}, nil
}

func editableValues(result config.EditableSettings) map[string]any { return result.Values() }

type RoomPage struct {
	Rooms      []storage.RoomSummary `json:"rooms"`
	NextCursor *string               `json:"next_cursor"`
}

func (s *Service) Rooms(ctx context.Context, query, cursor string, limit int, order storage.AdminRoomOrder, live *presence.Service, now time.Time) (RoomPage, error) {
	if limit < 1 || limit > MaxPageSize || len(query) > 64 {
		return RoomPage{}, collaboration.ErrInvalidRequest
	}
	rooms, err := s.repo.ListAdminRooms(ctx, strings.ToLower(query), cursor, limit+1, order)
	if err != nil {
		return RoomPage{}, fmt.Errorf("list administrator rooms: %w", err)
	}
	result := RoomPage{Rooms: rooms}
	if len(rooms) > limit {
		result.Rooms = rooms[:limit]
		next := order.Cursor(rooms[limit-1])
		result.NextCursor = &next
	}
	for i := range result.Rooms {
		room := &result.Rooms[i]
		end := now
		if !room.ClosedAt.IsZero() {
			end = room.ClosedAt
		}
		room.DurationMS = max(0, end.Sub(room.CreatedAt).Milliseconds())
		room.Online = live.Snapshot(room.Alias, now).ParticipantCount
	}
	return result, nil
}

func (s *Service) Review(ctx context.Context, id string, session Session) (storage.Joined, string, error) {
	token := access.SessionToken()
	joined, err := s.repo.DelegateReview(ctx, id, access.Hash(token), session.ExpiresAt)
	if err != nil {
		return storage.Joined{}, "", fmt.Errorf("delegate room review: %w", err)
	}
	return joined, token, nil
}

func (s *Service) DeleteRoom(ctx context.Context, id string) (string, error) {
	alias, err := s.repo.DeleteRoom(ctx, id)
	if err != nil {
		return "", fmt.Errorf("delete administrator room: %w", err)
	}
	return alias, nil
}
