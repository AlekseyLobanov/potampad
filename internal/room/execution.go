package room

import (
	"context"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func (s *Service) SetExecution(ctx context.Context, actor collaboration.Actor, req storage.SetExecutionRequest) (storage.SetExecutionReply, error) {
	reply, err := s.repo.SetExecution(ctx, actor, req)
	if err != nil {
		return reply, fmt.Errorf("set room execution: %w", err)
	}
	return reply, nil
}

func (s *Service) StartRun(ctx context.Context, actor collaboration.Actor, req storage.StartRunRequest) (storage.StartRunReply, error) {
	reply, err := s.repo.StartRun(ctx, actor, req)
	if err != nil {
		return reply, fmt.Errorf("start room run: %w", err)
	}
	return reply, nil
}

func (s *Service) FinishRun(ctx context.Context, actor collaboration.Actor, id string, req storage.FinishRunRequest) (storage.RunTerminalReply, error) {
	reply, err := s.repo.FinishRun(ctx, actor, id, req)
	if err != nil {
		return reply, fmt.Errorf("finish room run: %w", err)
	}
	return reply, nil
}

func (s *Service) StopRun(ctx context.Context, actor collaboration.Actor, id string, req storage.StopRunRequest) (storage.RunTerminalReply, error) {
	reply, err := s.repo.StopRun(ctx, actor, id, req)
	if err != nil {
		return reply, fmt.Errorf("stop room run: %w", err)
	}
	return reply, nil
}

func (s *Service) AllowExecution(roomID, participantID string, terminal bool) protection.Decision {
	scope := "execution"
	if terminal {
		scope = "execution_terminal"
	}
	return s.rate.Allow(scope, roomID+":"+participantID, time.Now())
}
