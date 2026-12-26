package protection

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

var (
	ErrProofRequired = errors.New("proof of work required")
	ErrProofInvalid  = errors.New("proof of work invalid")
	ErrProofExpired  = errors.New("proof of work expired")
)

const MaxProofBytes = 12288

type issuedProof struct {
	challenge       altcha.Challenge
	action, subject string
	expires         time.Time
	consumed, busy  bool
}
type PoW struct {
	policy   func() config.Protection
	secret   string
	mu       sync.Mutex
	issued   map[string]*issuedProof
	inFlight int
}

func NewPoW(policy func() config.Protection, secret string) *PoW {
	return &PoW{policy: policy, secret: secret, issued: make(map[string]*issuedProof)}
}

func (p *PoW) Issue(action, subject string, now time.Time) (altcha.Challenge, error) {
	cfg := p.policy()
	if action != "create" && action != "export" || p.secret == "" {
		return altcha.Challenge{}, ErrProofInvalid
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var earliest time.Time
	for nonce, entry := range p.issued {
		if !now.Before(entry.expires) {
			delete(p.issued, nonce)
		} else {
			earliest = minTime(earliest, entry.expires)
		}
	}
	if len(p.issued) >= cfg.TrackerCapacity {
		return altcha.Challenge{}, RateError{RetryAfter: earliest.Sub(now)}
	}
	cost := cfg.PoW.CreateCost
	if action == "export" {
		cost = cfg.PoW.ExportCost
	}
	expiry := now.Add(cfg.PoW.TTL)
	challenge, err := altcha.CreateChallenge(altcha.CreateChallengeOptions{Algorithm: "PBKDF2/SHA-256", Cost: cost, DeriveKey: altcha.DeriveKeyPBKDF2(), HMACSignatureSecret: p.secret, ExpiresAt: &expiry, Data: map[string]any{"action": action}})
	if err != nil {
		return altcha.Challenge{}, ErrProofInvalid
	}
	p.issued[challenge.Parameters.Nonce] = &issuedProof{challenge: challenge, action: action, subject: subject, expires: expiry}
	return challenge, nil
}

func minTime(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func (p *PoW) Verify(ctx context.Context, action, subject, raw string, now time.Time) error {
	if raw == "" {
		return ErrProofRequired
	}
	if len(raw) > MaxProofBytes {
		return ErrProofInvalid
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil {
		return ErrProofInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.DisallowUnknownFields()
	var payload altcha.Payload
	if err := decoder.Decode(&payload); err != nil {
		return ErrProofInvalid
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return ErrProofInvalid
	}
	entry, err := p.reserve(payload, action, subject, now)
	if err != nil {
		return fmt.Errorf("verify proof request: %w", err)
	}
	defer func() { p.mu.Lock(); entry.busy = false; p.inFlight--; p.mu.Unlock() }()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify proof request: %w", err)
	}
	// Verify only the originally issued parameters. Submitted parameters never
	// select server algorithms, work factors, expiry or authorization context.
	result, err := altcha.VerifySolution(altcha.VerifySolutionOptions{Challenge: entry.challenge, Solution: payload.Solution, DeriveKey: altcha.DeriveKeyPBKDF2(), HMACSignatureSecret: p.secret})
	if result.Expired {
		return ErrProofExpired
	}
	if err != nil || !result.Verified {
		return ErrProofInvalid
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify proof request: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry.consumed {
		return ErrProofInvalid
	}
	entry.consumed = true
	return nil
}

func (p *PoW) reserve(payload altcha.Payload, action, subject string, now time.Time) (*issuedProof, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.issued[payload.Challenge.Parameters.Nonce]
	if entry == nil || entry.action != action || entry.subject != subject || entry.consumed || entry.busy || entry.challenge.Signature != payload.Challenge.Signature {
		return nil, ErrProofInvalid
	}
	if !now.Before(entry.expires) {
		return nil, ErrProofExpired
	}
	if p.inFlight >= p.policy().PoW.MaxConcurrent {
		return nil, RateError{RetryAfter: time.Second}
	}
	entry.busy = true
	p.inFlight++
	return entry, nil
}
