//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	historyexport "github.com/AlekseyLobanov/potampad/internal/export"
)

func TestPortableHistoryExportVersions(t *testing.T) {
	for _, tc := range []struct {
		name          string
		version       int
		seq           int
		finalRevision int
		valid         bool
	}{
		{"legacy", 1, 1, 0, true},
		{"current", historyexport.FormatVersion, 1, 0, true},
		{"unsupported", historyexport.FormatVersion + 1, 1, 0, false},
		{"event_gap", historyexport.FormatVersion, 2, 0, false},
		{"revision_mismatch", historyexport.FormatVersion, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := fmt.Sprintf(`{"format":"potampad-history","format_version":%d,"cut":{"through_event_seq":1,"through_revision":0,"through_review_seq":0,"room_status_at_cut":"open"},"review":{"through_event_seq":1,"through_review_seq":0,"note_versions":[]},"events":[{"seq":%d}],"final_document":{"revision":%d,"text":"","language":"python"}}`, tc.version, tc.seq, tc.finalRevision)
			err := checkExport(json.NewDecoder(strings.NewReader(archive)))
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}
