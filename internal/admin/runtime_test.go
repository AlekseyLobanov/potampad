package admin

import (
	"context"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

type runtimeDefaults struct{}

func (runtimeDefaults) AdminDefaults(context.Context) (storage.AdminDefaults, error) {
	return storage.AdminDefaults{Version: 3}, nil
}

func TestNewerAppliedVersionIsNotPending(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	runtime := runtimeconfig.New(cfg, zap.NewNop(), runtimeDefaults{})
	if err := runtime.Refresh(t.Context(), "startup"); err != nil {
		t.Fatal(err)
	}
	service := &Service{runtime: runtime, resolve: cfg.ResolveSettings}
	reply, err := service.project(storage.AdminDefaults{Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	if reply.ActivationPending || reply.ActiveVersion == nil || *reply.ActiveVersion != 3 {
		t.Fatal("newer active revision misreported as pending")
	}
}
