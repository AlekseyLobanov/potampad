package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	decimalMegabyte             = 1000000
	binaryMegabyte              = 1048576
	defaultAnalyticsIdleTTL     = 10 * time.Minute
	defaultAnalyticsOverviewTTL = 5 * time.Second
)

type AnalyticsCache struct {
	Enabled        bool          `mapstructure:"enabled"      json:"enabled"`
	MaxMemory      string        `mapstructure:"max_memory"   json:"max_memory"`
	MaxMemoryBytes int           `mapstructure:"-"            json:"max_memory_bytes"`
	IdleTTL        time.Duration `mapstructure:"idle_ttl"     json:"idle_ttl"`
	OverviewTTL    time.Duration `mapstructure:"overview_ttl" json:"overview_ttl"`
}

func (c *AnalyticsCache) validate() error {
	raw := strings.ToLower(strings.TrimSpace(c.MaxMemory))
	multiplier := int64(decimalMegabyte)
	switch {
	case strings.HasSuffix(raw, "mib"):
		multiplier = binaryMegabyte
		raw = strings.TrimSuffix(raw, "mib")
	case strings.HasSuffix(raw, "mb"):
		raw = strings.TrimSuffix(raw, "mb")
	default:
		return fmt.Errorf("analytics cache memory unit: %w", errInvalidConfig)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(raw), 10, strconv.IntSize)
	if err != nil || size <= 0 || size > math.MaxInt/multiplier || c.IdleTTL <= 0 || c.OverviewTTL < 0 || c.OverviewTTL > defaultAnalyticsOverviewTTL {
		return fmt.Errorf("analytics cache limits: %w", errInvalidConfig)
	}
	c.MaxMemoryBytes = int(size * multiplier)
	return nil
}
