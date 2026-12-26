package protection

import (
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

var ErrRateLimited = errors.New("request rate limited")

type RateError struct{ RetryAfter time.Duration }

func (e RateError) Error() string { return "request rate limited" }
func (e RateError) Unwrap() error { return ErrRateLimited }

type Decision struct {
	Allowed    bool
	RetryAfter time.Duration
}

func (d Decision) Err() error {
	if d.Allowed {
		return nil
	}
	return RateError{RetryAfter: d.RetryAfter}
}

func RetrySeconds(duration time.Duration) int64 { return max(1, int64(math.Ceil(duration.Seconds()))) }

type bucket struct {
	tokens     float64
	last, seen time.Time
	rate       config.Rate
}
type (
	identity struct{ scope, key string }
	shard    struct {
		mu       sync.Mutex
		entries  map[identity]*bucket
		overflow map[string]*bucket
	}
)

const (
	fnvOffset = 2166136261
	fnvPrime  = 16777619
)

type Limiter struct {
	policy func() config.Protection
	shards [16]shard
}

func NewLimiter(policy func() config.Protection) *Limiter { return &Limiter{policy: policy} }

func (l *Limiter) Allow(scope, key string, now time.Time) Decision {
	return l.decide(scope, key, now, true)
}

// Check does not charge successful API authentication against failure budgets.
func (l *Limiter) Check(scope, key string, now time.Time) Decision {
	return l.decide(scope, key, now, false)
}

func keyHash(scope, key string) uint32 {
	hash := uint32(fnvOffset)
	for i := range len(scope) {
		hash = (hash ^ uint32(scope[i])) * fnvPrime
	}
	for i := range len(key) {
		hash = (hash ^ uint32(key[i])) * fnvPrime
	}
	return hash
}

func (l *Limiter) decide(scope, key string, now time.Time, charge bool) Decision {
	policy := l.policy()
	rule := policy.Rate(strings.TrimPrefix(scope, "coarse:"))
	if strings.HasPrefix(scope, "coarse:") {
		rule.PerMinute *= float64(policy.CoarseMultiplier)
		rule.Burst *= policy.CoarseMultiplier
	}
	if rule.PerMinute <= 0 || rule.Burst < 1 {
		return Decision{RetryAfter: time.Minute}
	}
	index := int(keyHash(scope, key) % uint32(len(l.shards)))
	s := &l.shards[index]
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[identity]*bucket)
		s.overflow = make(map[string]*bucket)
	}
	id := identity{scope, key}
	entry := s.entries[id]
	if entry == nil {
		capacity := policy.TrackerCapacity / len(l.shards)
		if index < policy.TrackerCapacity%len(l.shards) {
			capacity++
		}
		if len(s.entries) >= capacity {
			for candidate, previous := range s.entries {
				refill(previous, now)
				if now.Sub(previous.seen) >= policy.IdleTTL && previous.tokens >= float64(previous.rate.Burst) {
					delete(s.entries, candidate)
				}
			}
		}
		if len(s.entries) < capacity {
			tokens := float64(rule.Burst)
			if previous := s.overflow[scope]; previous != nil {
				refill(previous, now)
				tokens = min(tokens, previous.tokens)
			}
			entry = &bucket{tokens: tokens, last: now, seen: now, rate: rule}
			s.entries[id] = entry
		} else {
			entry = s.overflow[scope]
			if entry == nil {
				entry = &bucket{tokens: float64(rule.Burst), last: now, seen: now, rate: rule}
				s.overflow[scope] = entry
			}
		}
	}
	refill(entry, now)
	entry.rate = rule
	entry.tokens = min(entry.tokens, float64(rule.Burst))
	entry.seen = now
	if entry.tokens < 1 {
		wait := time.Duration(math.Ceil((1 - entry.tokens) * float64(time.Minute) / rule.PerMinute))
		return Decision{RetryAfter: max(time.Nanosecond, wait)}
	}
	if charge {
		entry.tokens--
	}
	return Decision{Allowed: true}
}

func refill(entry *bucket, now time.Time) {
	if now.After(entry.last) {
		entry.tokens = min(float64(entry.rate.Burst), entry.tokens+now.Sub(entry.last).Minutes()*entry.rate.PerMinute)
		entry.last = now
	}
}
