package storage

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

// Values are serialized to bound retained payload memory and isolate callers.
// A conservative per-entry charge covers list/index overhead and allocation rounding.
const analyticsEntryOverhead = 512

type analyticsCacheEntry struct {
	key     string
	family  string
	version int64
	data    []byte
	usedAt  time.Time
	builtAt time.Time
	ttl     time.Duration
	size    int
}

type AnalyticsCacheStats struct {
	OverviewRequests uint64                `json:"overview_requests"`
	OverviewQueries  uint64                `json:"overview_queries"`
	OverviewRows     uint64                `json:"overview_rows_read"`
	OverviewSQLNS    uint64                `json:"overview_sql_ns"`
	Config           config.AnalyticsCache `json:"config"`
	Hits             uint64                `json:"hits"`
	Misses           uint64                `json:"misses"`
	Evictions        uint64                `json:"evictions"`
	Rejected         uint64                `json:"rejected"`
	Bytes            int                   `json:"bytes"`
	Builds           uint64                `json:"builds"`
	BuildNS          uint64                `json:"build_ns"`
}

type analyticsCache struct {
	peakEntries int
	flights     map[string]chan struct{}
	available   chan struct{}
	mu          sync.Mutex
	stats       AnalyticsCacheStats
	entries     map[string]*list.Element
	families    map[string]*list.Element
	lru         list.List
}

func (s *Rooms) ConfigureAnalyticsCache(cfg config.AnalyticsCache) {
	if cfg.MaxMemoryBytes > 0 {
		s.analyticsCache = &analyticsCache{stats: AnalyticsCacheStats{Config: cfg}, entries: map[string]*list.Element{}, families: map[string]*list.Element{}, flights: map[string]chan struct{}{}, available: make(chan struct{})}
	}
}

func (s *Rooms) AnalyticsCacheStats() AnalyticsCacheStats {
	c := s.analyticsCache
	var result AnalyticsCacheStats
	if c != nil {
		c.mu.Lock()
		c.expire(time.Now())
		result = c.stats
		c.mu.Unlock()
	}
	result.OverviewRequests = s.overviewMetrics.requests.Load()
	result.OverviewQueries = s.overviewMetrics.queries.Load()
	result.OverviewRows = s.overviewMetrics.rows.Load()
	result.OverviewSQLNS = s.overviewMetrics.queryNS.Load()
	return result
}

func (c *analyticsCache) expire(now time.Time) {
	for element := c.lru.Back(); element != nil; {
		previous := element.Prev()
		entry := element.Value.(*analyticsCacheEntry)
		if now.Sub(entry.usedAt) >= c.stats.Config.IdleTTL || (entry.ttl > 0 && now.Sub(entry.builtAt) >= entry.ttl) {
			c.remove(element)
		}
		element = previous
	}
}

func (c *analyticsCache) remove(element *list.Element) {
	entry := element.Value.(*analyticsCacheEntry)
	delete(c.entries, entry.key)
	if entry.family != "" {
		delete(c.families, entry.family)
	}
	c.lru.Remove(element)
	c.stats.Bytes -= entry.size
	c.stats.Evictions++
	// Maps retain their capacity after deletes. Rebuild when the live set has
	// shrunk enough that per-entry accounting would otherwise undercharge it.
	if len(c.entries)*2 < c.peakEntries {
		c.compactIndex()
	}
}

func (c *analyticsCache) discard(key string, builtAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.entries[key]; element != nil && element.Value.(*analyticsCacheEntry).builtAt.Equal(builtAt) {
		c.remove(element)
	}
}

func (c *analyticsCache) get(key string, now time.Time, target any) bool {
	if c == nil || !c.stats.Config.Enabled {
		return false
	}
	c.mu.Lock()
	c.expire(now)
	element := c.entries[key]
	if element == nil {
		c.stats.Misses++
		c.mu.Unlock()
		return false
	}
	entry := element.Value.(*analyticsCacheEntry)
	entry.usedAt = now
	c.lru.MoveToFront(element)
	c.stats.Hits++
	data := entry.data
	c.mu.Unlock()
	return json.Unmarshal(data, target) == nil
}

// previous returns the newest retained version strictly before the requested
// cut. Callers must still authorize the request and verify its current cut.
func (c *analyticsCache) previous(family string, version int64, now time.Time, target any) bool {
	c.mu.Lock()
	c.expire(now)
	element := c.families[family]
	if element == nil || element.Value.(*analyticsCacheEntry).version >= version {
		c.mu.Unlock()
		return false
	}
	entry := element.Value.(*analyticsCacheEntry)
	entry.usedAt = now
	c.lru.MoveToFront(element)
	data := entry.data
	c.mu.Unlock()
	return json.Unmarshal(data, target) == nil
}

func (c *analyticsCache) put(key string, built time.Time, ttl time.Duration, value any) {
	c.putVersion(key, "", 0, built, ttl, value)
}

func (c *analyticsCache) putVersion(key, family string, version int64, built time.Time, ttl time.Duration, value any) {
	if c == nil || !c.stats.Config.Enabled {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	size := cap(data) + len(key) + len(family) + analyticsEntryOverhead
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Builds++
	c.stats.BuildNS += uint64(max(0, now.Sub(built).Nanoseconds()))
	if size > c.stats.Config.MaxMemoryBytes/8 || (ttl > 0 && now.Sub(built) >= ttl) {
		c.stats.Rejected++
		return
	}
	c.expire(now)
	if old := c.families[family]; family != "" && old != nil {
		if old.Value.(*analyticsCacheEntry).version > version {
			return
		}
		c.remove(old)
	}
	if old := c.entries[key]; old != nil {
		if old.Value.(*analyticsCacheEntry).builtAt.After(built) {
			return
		}
		c.remove(old)
	}
	for c.stats.Bytes+size > c.stats.Config.MaxMemoryBytes {
		c.remove(c.lru.Back())
	}
	entry := &analyticsCacheEntry{key: key, family: family, version: version, data: data, usedAt: now, builtAt: built, ttl: ttl, size: size}
	c.entries[key] = c.lru.PushFront(entry)
	if family != "" {
		c.families[family] = c.entries[key]
	}
	c.stats.Bytes += size
	c.peakEntries = max(c.peakEntries, len(c.entries))
}

const maxAnalyticsBuilds = 2

type analyticsWaitError struct{ done <-chan struct{} }

func (e *analyticsWaitError) Error() string { return "analytics computation pending" }
func waitAnalytics(ctx context.Context, err error) (bool, error) {
	var waiting *analyticsWaitError
	if !errors.As(err, &waiting) {
		return false, err
	}
	select {
	case <-waiting.done:
		return true, nil
	case <-ctx.Done():
		return false, fmt.Errorf("wait for analytics: %w", ctx.Err())
	}
}

// A follower must close its DB transaction before waiting. A second lookup
// after waiting reauthorizes the request and resolves the actual cut again.
func (c *analyticsCache) claim(key string) (func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if flight := c.flights[key]; flight != nil {
		return nil, &analyticsWaitError{done: flight}
	}
	if c.entries[key] != nil {
		done := make(chan struct{})
		close(done)
		return nil, &analyticsWaitError{done: done}
	}
	if len(c.flights) >= maxAnalyticsBuilds {
		return nil, &analyticsWaitError{done: c.available}
	}
	done := make(chan struct{})
	c.flights[key] = done
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.flights, key)
		close(done)
		close(c.available)
		c.available = make(chan struct{})
	}, nil
}

func (s *Rooms) ExpireAnalyticsCache(now time.Time) {
	if c := s.analyticsCache; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.expire(now)
	}
}

func (c *analyticsCache) compactIndex() {
	entries := make(map[string]*list.Element, len(c.entries))
	families := make(map[string]*list.Element, len(c.families))
	maps.Copy(entries, c.entries)
	maps.Copy(families, c.families)
	c.entries, c.families = entries, families
	c.peakEntries = len(entries)
}

// Query metrics are accumulated once per SQL statement, including row iteration.
// This also reports the uncached path and uses no room-specific labels.
type groupOverviewMetrics struct{ requests, queries, rows, queryNS atomic.Uint64 }

func (s *Rooms) observeOverviewSQL(start time.Time, rows uint64) {
	s.overviewMetrics.queries.Add(1)
	s.overviewMetrics.rows.Add(rows)
	s.overviewMetrics.queryNS.Add(uint64(max(0, time.Since(start).Nanoseconds())))
}
