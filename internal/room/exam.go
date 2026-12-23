package room

import (
	"context"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) Availability(ctx context.Context, alias string) (storage.Availability, error) {
	result, err := s.repo.Availability(ctx, alias)
	if err != nil {
		return storage.Availability{}, fmt.Errorf("room availability: %w", err)
	}
	return result, nil
}

func (s *Service) ExamState(ctx context.Context, actor collaboration.Actor) (storage.ExamState, error) {
	result, err := s.repo.ExamState(ctx, actor)
	if err != nil {
		return storage.ExamState{}, fmt.Errorf("room exam state: %w", err)
	}
	return result, nil
}

func (s *Service) ListAdmissions(ctx context.Context, actor storage.Principal, id string, page storage.ClassroomPage) ([]storage.Admission, error) {
	result, err := s.repo.ListAdmissions(ctx, actor, id, page)
	if err != nil {
		return nil, fmt.Errorf("room admissions: %w", err)
	}
	return result, nil
}

func (s *Service) RevokeAdmission(ctx context.Context, actor storage.Principal, id, participant string) error {
	if err := s.repo.RevokeAdmission(ctx, actor, id, participant); err != nil {
		return fmt.Errorf("reset room admission: %w", err)
	}
	return nil
}
