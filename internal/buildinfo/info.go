package buildinfo

import (
	"encoding/hex"
	"runtime/debug"
	"strings"
)

type Info struct {
	Version       *string `json:"version"`
	Backend       *string `json:"backend_commit"`
	Frontend      *string `json:"frontend_commit"`
	BackendDirty  bool    `json:"-"`
	FrontendDirty bool    `json:"-"`
}

func Current() Info {
	b := backend
	if b == "" {
		vcs, _ := debug.ReadBuildInfo()
		b = Revision(vcs)
	}
	return New(version, b, frontend)
}

func New(version, backend, frontend string) Info {
	b, bd := split(backend)
	f, fd := split(frontend)
	return Info{Version: optional(version), Backend: b, Frontend: f, BackendDirty: bd, FrontendDirty: fd}
}

func optional(value string) *string {
	if value == "" || value == "unknown" {
		return nil
	}
	return &value
}

func split(value string) (*string, bool) {
	commit := strings.TrimSuffix(value, "-dirty")
	if len(commit) != 40 || strings.ToLower(commit) != commit {
		return nil, false
	}
	if _, err := hex.DecodeString(commit); err != nil {
		return nil, false
	}
	return &commit, strings.HasSuffix(value, "-dirty")
}

func Revision(info *debug.BuildInfo) string {
	var revision string
	var dirty bool
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				dirty = setting.Value == "true"
			}
		}
	}
	if dirty && revision != "" {
		revision += "-dirty"
	}
	return revision
}

func Short(commit *string, dirty bool) string {
	if commit == nil || len(*commit) < 8 {
		return "unknown"
	}
	result := (*commit)[:8]
	if dirty {
		result += "-dirty"
	}
	return result
}

func (i Info) Label() string {
	if i.Version != nil {
		return "PotamPad v" + *i.Version
	}
	return "PotamPad · Web " + Short(i.Frontend, i.FrontendDirty) + " · Server " + Short(i.Backend, i.BackendDirty)
}
