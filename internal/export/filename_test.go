package export

import (
	"testing"
	"time"
)

func TestHistoryFilename(t *testing.T) {
	stamp := time.Date(2026, 12, 21, 0, 0, 0, 0, time.FixedZone("local", 3600))
	cut := Cut{Alias: "amber-river", ExportedAt: stamp, Boundary: Boundary{Revision: 136, Status: "closed"}}
	if got := HistoryFilename(cut); got != "amber-river-2026-12-20-r136-history.json" {
		t.Fatal(got)
	}
	cut.Boundary.Status = "open"
	if got := HistoryFilename(cut); got != "amber-river-2026-12-20-r136-live-history.json" {
		t.Fatal(got)
	}
	cut.Alias = "../malicious\r\n"
	if got := HistoryFilename(cut); got != "potampad-2026-12-20-r136-live-history.json" {
		t.Fatal(got)
	}
}
