// Package protection enforces configurable, process-local admission budgets and
// proof-of-work checks. It consumes validated configuration snapshots, keeps
// bounded concurrent state, and returns transport-independent retry decisions.
// HTTP handlers remain responsible for authentication, authorization and CSRF.
// Multiple replicas require shared limiter and proof-consumption state.
package protection
