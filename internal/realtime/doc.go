// Package realtime routes process-local wake-ups and ephemeral notices.
// Consumers recover durable events by reading their SQL cursor, including
// after skipped notifications or process restarts.
package realtime
