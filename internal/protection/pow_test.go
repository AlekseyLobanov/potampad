package protection

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

func proofPayload(t *testing.T, challenge altcha.Challenge) string {
	t.Helper()
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: challenge, DeriveKey: altcha.DeriveKeyPBKDF2(), Timeout: time.Second})
	if err != nil || solution == nil {
		t.Fatalf("solve: %v", err)
	}
	raw, err := json.Marshal(altcha.Payload{Challenge: challenge, Solution: *solution})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestProofScopeExpiryConsumptionAndRestart(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.PoW.CreateEnabled = true
	cfg.PoW.CreateCost = 1
	cfg.TrackerCapacity = 1
	p := NewPoW(func() config.Protection { return cfg }, "test-secret")
	now := time.Now()
	challenge, err := p.Issue("create", "ip", now)
	if err != nil {
		t.Fatal(err)
	}
	payload := proofPayload(t, challenge)
	if err := p.Verify(t.Context(), "export", "ip", payload, now); err == nil {
		t.Fatal("wrong action accepted")
	}
	if err := p.Verify(t.Context(), "create", "another", payload, now); err == nil {
		t.Fatal("wrong subject accepted")
	}
	if _, err := p.Issue("create", "ip", now); err == nil {
		t.Fatal("registry exceeded capacity")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for range 4 {
		wg.Go(func() {
			if p.Verify(t.Context(), "create", "ip", payload, now) == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("consumed %d times", success)
	}
	if _, err := p.Issue("create", "ip", now); err == nil {
		t.Fatal("unexpired consumed record evicted")
	}
	restarted := NewPoW(func() config.Protection { return cfg }, "test-secret")
	if restarted.Verify(t.Context(), "create", "ip", payload, now) == nil {
		t.Fatal("pre-restart proof accepted")
	}
	if p.Verify(t.Context(), "create", "ip", payload, now.Add(cfg.PoW.TTL+time.Second)) == nil {
		t.Fatal("expired proof accepted")
	}
	if _, err := p.Issue("create", "ip", now.Add(cfg.PoW.TTL+time.Second)); err != nil {
		t.Fatal("expired registry not reclaimed", err)
	}
}

func TestProofInvalidInputs(t *testing.T) {
	cfg := config.DefaultProtection()
	p := NewPoW(func() config.Protection { return cfg }, "test-secret")
	for _, raw := range []string{"", "!", base64.StdEncoding.EncodeToString([]byte(`{"unexpected":1}`))} {
		if p.Verify(t.Context(), "create", "ip", raw, time.Now()) == nil {
			t.Fatal("invalid proof accepted")
		}
	}
}

func TestProofCapacityRetryUsesIssuedExpiryAfterTTLChange(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.TrackerCapacity = 1
	p := NewPoW(func() config.Protection { return cfg }, "test-secret")
	now := time.Now()
	issuedTTL := cfg.PoW.TTL
	if _, err := p.Issue("create", "ip", now); err != nil {
		t.Fatal(err)
	}
	cfg.PoW.TTL = time.Second
	_, err := p.Issue("create", "ip", now)
	var rate RateError
	if !errors.As(err, &rate) || rate.RetryAfter != issuedTTL {
		t.Fatalf("retry does not match stored expiry: %v", err)
	}
}
