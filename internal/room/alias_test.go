package room

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"go.uber.org/zap"
)

type aliasLookup struct {
	repository
	reserved, checked int
	err               error
}

func (r *aliasLookup) AliasReserved(context.Context, string) (bool, error) {
	r.checked++
	return r.checked <= r.reserved, r.err
}

func TestSuggestAliasRetriesReservedCandidates(t *testing.T) {
	const attempts = 3
	rules := alias.DefaultRules()
	cfg := Config{Alias: config.Alias{
		WordlistID: rules.WordlistID, WordCount: rules.WordCount,
		MinLength: rules.MinLength, MaxLength: rules.MaxLength, GenerationAttempts: attempts,
	}}
	failed := errors.New("alias lookup failed")
	for _, tc := range []struct {
		name        string
		reserved    int
		lookupError error
		wantChecks  int
		wantAlias   bool
	}{
		{name: "free after a collision", reserved: 1, wantChecks: 2, wantAlias: true},
		{name: "all candidates taken", reserved: attempts, wantChecks: attempts},
		{name: "lookup failure", lookupError: failed, wantChecks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &aliasLookup{reserved: tc.reserved, err: tc.lookupError}
			service, err := NewService(cfg, zap.NewNop(), repo)
			if err != nil {
				t.Fatal(err)
			}
			suggested, err := service.SuggestAlias(t.Context())
			if !errors.Is(err, tc.lookupError) || repo.checked != tc.wantChecks || (suggested != "") != tc.wantAlias {
				t.Fatalf("got alias %q, error %v and %d lookups", suggested, err, repo.checked)
			}
			if tc.wantAlias && len(strings.Split(suggested, "-")) != rules.WordCount {
				t.Fatalf("unexpected generated alias %q", suggested)
			}
		})
	}
}
