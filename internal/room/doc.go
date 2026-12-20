// Package room orchestrates alias selection, room creation, and session
// bootstrap. It combines deployment defaults and persisted settings while
// the repository holds the creation transaction. HTTP transport and SQL
// implementation are outside the service.
package room
