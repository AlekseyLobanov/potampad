package export

import (
	"fmt"
	"strings"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

// HistoryFilename identifies the snapshot for all individual history downloads.
// Classroom ZIP member names remain independent of download filenames.
func HistoryFilename(cut Cut) string {
	name := strings.ToLower(cut.Alias)
	// Persisted room aliases are ASCII words separated by hyphens. Keep the
	// attachment filename safe even if called with an inconsistent stored alias.
	if name == "" || strings.IndexFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
	}) >= 0 {
		name = "potampad"
	}
	suffix := ""
	if cut.Boundary.Status != access.ClosedStatus {
		suffix = "-live"
	}
	return fmt.Sprintf("%s-%s-r%d%s-history.json", name, cut.ExportedAt.UTC().Format("2006-01-02"), cut.Boundary.Revision, suffix)
}
