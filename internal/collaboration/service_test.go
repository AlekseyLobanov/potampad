package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestBatchOriginalIdentity(t *testing.T) {
	request := BatchRequest{
		ProtocolVersion: 1, BatchID: "test-batch", ClientID: "test-client",
		Updates: []Edit{{Changes: json.RawMessage(`[[0,"я"]]`)}},
	}
	first, err := prepareBatch(request)
	if err != nil {
		t.Fatal(err)
	}
	request.Updates[0].Changes = json.RawMessage(` [ [ 0, "\u044f" ] ] `)
	normalized, err := prepareBatch(request)
	if err != nil || normalized.Fingerprint != first.Fingerprint {
		t.Fatalf("equivalent wire forms have different identities: %v", err)
	}
	request.Updates[0].Changes = json.RawMessage(`[[0,"\ud800"]]`)
	if _, err := prepareBatch(request); !errors.Is(err, ErrInvalidChanges) {
		t.Fatalf("invalid original Unicode: %v", err)
	}
	request.ProtocolVersion = 2
	if _, err := prepareBatch(request); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid protocol version: %v", err)
	}
}

type acceptingStore struct {
	err error
}

func (s acceptingStore) CommitBatch(_ context.Context, _ Actor, b Batch) (BatchResult, error) {
	return BatchResult{Receipt: Receipt{BatchID: b.BatchID}}, s.err
}

func (s acceptingStore) ReadReceipt(_ context.Context, _ Actor, _, _ string) (Receipt, error) {
	return Receipt{EventSeq: 5}, s.err
}

func (s acceptingStore) ReadSync(_ context.Context, _ Actor, _ string, _ int64, _ int) (SyncPage, error) {
	return SyncPage{NextEventSeq: 5}, s.err
}

func (s acceptingStore) ReadDocument(context.Context, Actor) (Document, error) {
	return Document{Text: "text"}, s.err
}

func (s acceptingStore) ChangeLanguage(_ context.Context, _ Actor, language string, _ int64) (Document, error) {
	return Document{Language: language}, s.err
}

func (s acceptingStore) RenameParticipant(_ context.Context, _ Actor, name string) (RenameResult, error) {
	return RenameResult{DisplayName: name}, s.err
}

func TestEditServiceRepositoryContract(t *testing.T) {
	ctx := t.Context()
	req := BatchRequest{ProtocolVersion: 1, BatchID: "test", Updates: []Edit{{Changes: json.RawMessage(`[[0,"a"]]`)}}}
	for _, storeErr := range []error{nil, ErrIdempotencyConflict} {
		svc := NewService(acceptingStore{err: storeErr})
		check := func(err error) {
			t.Helper()
			if !errors.Is(err, storeErr) {
				t.Fatalf("error %v, want %v", err, storeErr)
			}
		}
		_, err := svc.PushBatch(ctx, Actor{}, req)
		check(err)
		_, err = svc.Receipt(ctx, Actor{}, "client", "batch")
		check(err)
		_, err = svc.Sync(ctx, Actor{}, "client", 0, 10)
		check(err)
		_, err = svc.Document(ctx, Actor{})
		check(err)
		_, err = svc.SetLanguage(ctx, Actor{}, "go", 5)
		check(err)
		_, err = svc.Rename(ctx, Actor{}, "  Taylor  ")
		check(err)
	}
}

func TestEditServiceValidation(t *testing.T) {
	ctx := t.Context()
	svc := NewService(acceptingStore{})
	if _, err := svc.PushBatch(ctx, Actor{}, BatchRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal(err)
	}
	if _, err := svc.Sync(ctx, Actor{}, "client", 0, 0); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal(err)
	}
	if _, err := svc.SetLanguage(ctx, Actor{}, "", -1); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatal(err)
	}
	for _, name := range []string{"", "x\x00y", strings.Repeat("x", maxNameLength+1)} {
		if _, err := svc.Rename(ctx, Actor{}, name); !errors.Is(err, ErrInvalidMetadata) {
			t.Fatal(err)
		}
	}
}
