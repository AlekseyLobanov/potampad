package buildinfo

import (
	"bytes"
	"encoding/json"
	"runtime/debug"
	"strings"
	"testing"
)

func TestInfo(t *testing.T) {
	b := strings.Repeat("67a2ee20", 5)
	f := strings.Repeat("5b06a8d6", 5)
	local := New("", b+"-dirty", f)
	if got := local.Label(); got != "PotamPad · Web 5b06a8d6 · Server 67a2ee20-dirty" {
		t.Fatal(got)
	}
	release := New("0.5.0", b, f)
	if release.Label() != "PotamPad v0.5.0" {
		t.Fatal(release.Label())
	}
	var data bytes.Buffer
	if err := json.NewEncoder(&data).Encode(release); err != nil || !strings.Contains(data.String(), b) || !strings.Contains(data.String(), f) {
		t.Fatal(data.String(), err)
	}
	if New("", "invalid", "abc").Backend != nil {
		t.Fatal("invalid commit")
	}
	if New("", "", "unknown").Label() != "PotamPad · Web unknown · Server unknown" {
		t.Fatal("unknown")
	}
	if Revision(nil) != "" {
		t.Fatal("nil")
	}
	vcs := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: b}, {Key: "vcs.modified", Value: "true"}}}
	if Revision(vcs) != b+"-dirty" {
		t.Fatal("vcs")
	}
	_ = Current()
}
