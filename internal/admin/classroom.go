package admin

import (
	"context"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) CreateManagedRoom(ctx context.Context, p storage.Principal, key string, in storage.ManagedRoomInput) (storage.ManagedRoom, error) {
	if s.alias.WordlistID != "" {
		in.AliasRules = &alias.Rules{WordlistID: s.alias.WordlistID, WordCount: s.alias.WordCount, MinLength: s.alias.MinLength, MaxLength: s.alias.MaxLength}
		in.AliasAttempts = s.alias.GenerationAttempts
	}
	in.ResolvePolicy = func(overrides settings.Overrides) (settings.Policy, error) {
		cfg, err := s.resolve(overrides)
		if err != nil {
			return settings.Policy{}, fmt.Errorf("resolve managed defaults: %w", err)
		}
		return cfg.RoomDefaults, nil
	}
	room, err := s.repo.CreateManagedRoom(ctx, p, key, in)
	if err != nil {
		return storage.ManagedRoom{}, fmt.Errorf("create managed room: %w", err)
	}
	return room, nil
}

func (s *Service) CreateRoomGroup(ctx context.Context, p storage.Principal, key string, in storage.GroupInput) (storage.RoomGroup, error) {
	group, err := s.repo.CreateRoomGroup(ctx, p, key, in)
	if err != nil {
		return storage.RoomGroup{}, fmt.Errorf("create room group: %w", err)
	}
	return group, nil
}

func (s *Service) GetRoomGroup(ctx context.Context, id string) (storage.RoomGroup, error) {
	group, err := s.repo.GetRoomGroup(ctx, id)
	if err != nil {
		return storage.RoomGroup{}, fmt.Errorf("get room group: %w", err)
	}
	return group, nil
}

func (s *Service) PatchRoomGroup(ctx context.Context, p storage.Principal, id string, in storage.GroupPatch) (storage.RoomGroup, error) {
	group, err := s.repo.PatchRoomGroup(ctx, p, id, in)
	if err != nil {
		return storage.RoomGroup{}, fmt.Errorf("patch room group: %w", err)
	}
	return group, nil
}

func (s *Service) ListRoomGroups(ctx context.Context, page storage.ClassroomPage) ([]storage.RoomGroup, error) {
	groups, err := s.repo.ListRoomGroups(ctx, page)
	if err != nil {
		return nil, fmt.Errorf("list room groups: %w", err)
	}
	return groups, nil
}

func (s *Service) GetManagedRoom(ctx context.Context, id string) (storage.ManagedRoom, error) {
	room, err := s.repo.GetManagedRoom(ctx, id)
	if err != nil {
		return storage.ManagedRoom{}, fmt.Errorf("get managed room: %w", err)
	}
	return room, nil
}

func (s *Service) ListManagedRooms(ctx context.Context, page storage.ClassroomPage) ([]storage.ManagedRoom, error) {
	rooms, err := s.repo.ListManagedRooms(ctx, page)
	if err != nil {
		return nil, fmt.Errorf("list managed rooms: %w", err)
	}
	return rooms, nil
}

func (s *Service) PatchManagedMetadata(ctx context.Context, p storage.Principal, id string, in storage.MetadataPatch) (storage.RoomMetadata, error) {
	metadata, err := s.repo.PatchManagedMetadata(ctx, p, id, in)
	if err != nil {
		return storage.RoomMetadata{}, fmt.Errorf("patch managed metadata: %w", err)
	}
	return metadata, nil
}

func (s *Service) RoomGroupSummary(ctx context.Context, id string) (storage.GroupSummary, error) {
	summary, err := s.repo.RoomGroupSummary(ctx, id)
	if err != nil {
		return storage.GroupSummary{}, fmt.Errorf("get group summary: %w", err)
	}
	return summary, nil
}

func (s *Service) CloseManagedRoom(ctx context.Context, p storage.Principal, id string) (storage.CloseResult, bool, error) {
	result, closed, err := s.repo.CloseManagedRoom(ctx, p, id)
	if err != nil {
		return storage.CloseResult{}, false, fmt.Errorf("close managed room: %w", err)
	}
	return result, closed, nil
}

func (s *Service) PatchManagedRoom(ctx context.Context, p storage.Principal, id string, in storage.ManagedRoomPatch) (storage.RoomMetadata, error) {
	result, err := s.repo.PatchManagedRoom(ctx, p, id, in)
	if err != nil {
		return storage.RoomMetadata{}, fmt.Errorf("patch managed room: %w", err)
	}
	return result, nil
}

func (s *Service) StartGroupAction(ctx context.Context, p storage.Principal, groupID, key string, in storage.GroupAction) (storage.Operation, error) {
	result, err := s.repo.StartGroupAction(ctx, p, groupID, key, in)
	if err != nil {
		return storage.Operation{}, fmt.Errorf("start group action: %w", err)
	}
	return result, nil
}

func (s *Service) ReadOperation(ctx context.Context, id string, limit int, cursor string) (storage.Operation, error) {
	result, err := s.repo.ReadOperation(ctx, id, limit, cursor)
	if err != nil {
		return storage.Operation{}, fmt.Errorf("read operation: %w", err)
	}
	return result, nil
}

func (s *Service) DeleteManagedRoom(ctx context.Context, p storage.Principal, id string) (string, error) {
	alias, err := s.repo.DeleteManagedRoom(ctx, p, id)
	if err != nil {
		return "", fmt.Errorf("delete managed room: %w", err)
	}
	return alias, nil
}

func (s *Service) DeleteManagedGroup(ctx context.Context, p storage.Principal, id, key string, in storage.DeleteGroupInput) error {
	if err := s.repo.DeleteManagedGroup(ctx, p, id, key, in); err != nil {
		return fmt.Errorf("delete managed group: %w", err)
	}
	return nil
}
