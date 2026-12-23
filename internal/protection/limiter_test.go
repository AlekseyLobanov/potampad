package protection

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

func TestLimiterRefillAndPolicyChanges(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.Limits.Create = config.Rate{PerMinute: 60, Burst: 2}
	l := NewLimiter(func() config.Protection { return cfg })
	now := time.Unix(100, 0)
	for range 2 {
		if !l.Allow("create", "one", now).Allowed {
			t.Fatal("burst rejected")
		}
	}
	denied := l.Allow("create", "one", now)
	if denied.Allowed || denied.RetryAfter != time.Second || !errors.Is(denied.Err(), ErrRateLimited) {
		t.Fatal(denied)
	}
	cfg.Limits.Create = config.Rate{PerMinute: 120, Burst: 2}
	if l.Allow("create", "one", now).Allowed {
		t.Fatal("policy update reset debt")
	}
	if !l.Allow("create", "one", now.Add(500*time.Millisecond)).Allowed {
		t.Fatal("updated refill missing")
	}
}

func TestLimiterCapacityAndIdleDoNotResetDebt(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.TrackerCapacity = 16
	cfg.IdleTTL = time.Second
	cfg.Limits.Create = config.Rate{PerMinute: 1, Burst: 2}
	l := NewLimiter(func() config.Protection { return cfg })
	now := time.Unix(100, 0)
	// Fill every shard's sole tracked entry; new identities use overflow budgets.
	for i := range 16 {
		var key string
		for candidate := 0; ; candidate++ {
			key = fmt.Sprint(i, "-", candidate)
			if int(keyHash("create", key)%16) == i {
				break
			}
		}
		for range 2 {
			if !l.Allow("create", key, now).Allowed {
				t.Fatal("burst")
			}
		}
		if l.Allow("create", key, now.Add(2*time.Second)).Allowed {
			t.Fatal("idle eviction reset debt")
		}
	}
	if !l.Allow("create", "new-overflow", now.Add(2*time.Second)).Allowed {
		t.Fatal("capacity rejects all new identities")
	}
	if !l.Allow("create", "new-overflow", now.Add(2*time.Second)).Allowed {
		t.Fatal("overflow burst missing")
	}
	if l.Allow("create", "new-overflow", now.Add(2*time.Second)).Allowed {
		t.Fatal("overflow unlimited")
	}
}

func TestLimiterConcurrentBudgetAndFailureAccounting(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.Limits.APIAuth = config.Rate{PerMinute: 1, Burst: 10}
	l := NewLimiter(func() config.Protection { return cfg })
	now := time.Unix(100, 0)
	for range 100 {
		if !l.Check("api_auth", "ip", now).Allowed {
			t.Fatal("success consumed failure budget")
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for range 100 {
		wg.Go(func() {
			if l.Allow("api_auth", "ip", now).Allowed {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if allowed != 10 {
		t.Fatal(allowed)
	}
	if l.Check("api_auth", "ip", now).Allowed {
		t.Fatal("failure budget not exhausted")
	}
}

func TestOverflowDebtSurvivesCapacityIncrease(t *testing.T) {
	cfg := config.DefaultProtection()
	cfg.TrackerCapacity = 16
	cfg.Limits.Create = config.Rate{PerMinute: 1, Burst: 2}
	l := NewLimiter(func() config.Protection { return cfg })
	now := time.Unix(100, 0)
	target := "overflow-user"
	index := keyHash("create", target) % 16
	var dummy string
	for i := 0; ; i++ {
		dummy = fmt.Sprint("dummy-", i)
		if keyHash("create", dummy)%16 == index {
			break
		}
	}
	l.Allow("create", dummy, now)
	for range 2 {
		if !l.Allow("create", target, now).Allowed {
			t.Fatal("overflow burst missing")
		}
	}
	cfg.TrackerCapacity = 32
	if l.Allow("create", target, now).Allowed {
		t.Fatal("capacity increase reset overflow debt")
	}
}
