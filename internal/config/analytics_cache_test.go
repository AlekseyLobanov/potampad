package config

import (
	"testing"
	"time"
)

func TestAnalyticsCacheDefaults(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.AnalyticsCache
	if !c.Enabled || c.MaxMemoryBytes != 10000000 || c.IdleTTL != 10*time.Minute || c.OverviewTTL != 5*time.Second {
		t.Fatalf("cache config %+v", c)
	}
	for _, invalid := range []string{`max_memory="0Mb"`, `max_memory="18446744073709551615MiB"`, `max_memory="10KB"`, `idle_ttl="0s"`, `overview_ttl="6s"`} {
		if _, err := Load(writeConfig(t, "[analytics_cache]\n"+invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	t.Setenv("POTAMPAD_ANALYTICS_CACHE_ENABLED", "false")
	t.Setenv("POTAMPAD_ANALYTICS_CACHE_MAX_MEMORY", "2MiB")
	cfg, err = Load("")
	if err != nil || cfg.AnalyticsCache.Enabled || cfg.AnalyticsCache.MaxMemoryBytes != 2097152 {
		t.Fatalf("cache env: %+v %v", cfg.AnalyticsCache, err)
	}
}
