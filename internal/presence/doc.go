// Package presence tracks live room clients and their ephemeral selections.
// The caller validates editor ownership and signals connection generation
// changes. Presence is never persisted in the room event log.
package presence
