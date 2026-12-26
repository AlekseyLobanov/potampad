// Package runtimeconfig publishes validated, immutable snapshots of global
// database configuration. Request admission reads policy directly from memory;
// a lifecycle-owned worker refreshes settings and records safe change logs and
// Prometheus metrics. Room policies remain persisted by storage, independently
// of these process-wide defaults and protection settings.
package runtimeconfig
