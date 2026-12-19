// Package logging builds the shared named Zap logger from config DTOs.
// Each output has its own format and severity threshold. Standard output is
// reserved for application responses. The caller owns the returned cleanup
// function and must call it after every consumer has stopped.
package logging
