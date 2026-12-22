package access

import (
	"strings"
	"testing"
)

func TestAPITokenEncoding(t *testing.T) {
	first, second := APIToken(), APIToken()
	if first == second || !ValidAPIToken(first) || !ValidAPIToken(second) {
		t.Fatal("API credentials must be random prefixed tokens")
	}
	for _, raw := range []string{"", SessionToken(), "room_" + strings.Repeat("A", 26), "api_" + strings.Repeat("A", 25), "api_" + strings.Repeat("A", 27), "api_" + strings.Repeat("a", 26), "api_" + strings.Repeat("A", 25) + "!"} {
		if ValidAPIToken(raw) {
			t.Fatalf("malformed API credential accepted: %q", raw)
		}
	}
}
