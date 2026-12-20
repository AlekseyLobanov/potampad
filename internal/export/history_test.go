package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
)

func TestPortableReplay(t *testing.T) {
	stamp := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	cut := Cut{
		ExportedAt: stamp, Alias: "demo", Boundary: Boundary{EventSeq: 2, Revision: 2, Status: "open"},
		Metadata: map[string]any{"settings_schema_version": 1},
		Initial:  Document{Text: "x😀y", Language: "python"},
		Final:    Document{Revision: 2, Text: "xβz", Language: "python"},
		Events: []Event{
			{Seq: 1, Type: "room.created", RecordedAt: stamp},
			{Seq: 2, Type: "edit.accepted", RecordedAt: stamp, Updates: []Edit{
				{Revision: 1, Changes: []changeset.PortableChange{{From: 1, To: 3, Insert: "β"}}},
				{Revision: 2, Changes: []changeset.PortableChange{{From: 2, To: 3, Insert: "z"}}},
			}},
		},
	}
	var out bytes.Buffer
	if err := Write(t.Context(), &out, cut); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Initial Document `json:"initial_document"`
		Final   Document `json:"final_document"`
		Events  []Event  `json:"events"`
	}
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	units := utf16.Encode([]rune(decoded.Initial.Text))
	for _, event := range decoded.Events {
		for _, update := range event.Updates {
			for _, op := range slices.Backward(update.Changes) {
				next := append([]uint16(nil), units[:op.From]...)
				next = append(next, utf16.Encode([]rune(op.Insert))...)
				units = append(next, units[op.To:]...)
			}
		}
	}
	if got := string(utf16.Decode(units)); got != decoded.Final.Text || got != "xβz" {
		t.Fatalf("independent replay = %q", got)
	}
	for _, forbidden := range []string{"token_hash", "reviewer_secret", "cookie", "trusted_proxies"} {
		if strings.Contains(out.String(), forbidden) {
			t.Fatalf("export leaked %s", forbidden)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Write(ctx, &out, cut); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write: %v", err)
	}
	if err := Write(t.Context(), failingWriter{}, cut); err == nil {
		t.Fatal("writer failure was ignored")
	}
}

func TestWriteRejectsInvalidMetadataBeforeWriting(t *testing.T) {
	var out bytes.Buffer
	cut := Cut{Metadata: map[string]any{"invalid": make(chan int)}}
	var marshalErr *json.UnsupportedTypeError
	if err := Write(t.Context(), &out, cut); !errors.As(err, &marshalErr) {
		t.Fatalf("write error = %v, want unsupported JSON type", err)
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %d bytes after failing to encode the header", out.Len())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, bytes.ErrTooLarge }
