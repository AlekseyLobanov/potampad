package room

import (
	"context"
	"errors"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

type taskPreviewRepository struct {
	repository
	err error
}

func (r taskPreviewRepository) TaskPreview(context.Context, string, string, string) (storage.TaskPreview, error) {
	return storage.TaskPreview{}, r.err
}

func (r taskPreviewRepository) TaskPreviewFile(context.Context, string, string, string, string, string, string) (storage.RoomFileInfo, []byte, error) {
	return storage.RoomFileInfo{}, nil, r.err
}

func (r taskPreviewRepository) ReviewerTaskBlocks(context.Context, string, string) (storage.TaskBlocks, error) {
	return storage.TaskBlocks{}, r.err
}

func TestTaskPreviewAuthorization(t *testing.T) {
	rules := alias.DefaultRules()
	repo := &taskPreviewRepository{}
	service, err := NewService(Config{Alias: config.Alias{WordlistID: rules.WordlistID, WordCount: rules.WordCount, MinLength: rules.MinLength, MaxLength: rules.MaxLength}}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	grant := access.ReviewerSecret(access.MinReviewerLength)
	for _, tc := range []struct {
		alias, grant  string
		repoErr, want error
	}{
		{"room-alias", grant, nil, nil},
		{"room-alias", "", storage.ErrRoomNotFound, storage.ErrRoomNotFound},
		{"room-alias", "!", nil, access.ErrInvalidReviewer},
		{"!", grant, nil, alias.ErrInvalidAlias},
	} {
		repo.err = tc.repoErr
		if _, err := service.TaskPreview(t.Context(), tc.alias, "token", tc.grant); !errors.Is(err, tc.want) {
			t.Fatalf("preview error %v, want %v", err, tc.want)
		}
		if _, _, err := service.TaskPreviewFile(t.Context(), tc.alias, "token", tc.grant, "file.csv", "1", "hash"); !errors.Is(err, tc.want) {
			t.Fatalf("preview file error %v, want %v", err, tc.want)
		}
	}
	repo.err = storage.ErrRoomNotFound
	if _, err := service.ReviewerTaskBlocks(t.Context(), "room-alias", "token"); !errors.Is(err, storage.ErrRoomNotFound) {
		t.Fatal(err)
	}
	repo.err = nil
	if _, err := service.ReviewerTaskBlocks(t.Context(), "room-alias", "token"); err != nil {
		t.Fatal(err)
	}
}
