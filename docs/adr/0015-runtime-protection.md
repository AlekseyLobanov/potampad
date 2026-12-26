# Runtime protection and browser proof of work

Global request budgets and proof-of-work settings are independent of saved room
policies. Startup TOML/env forms the base; versioned administrator overrides are
validated and published as immutable snapshots. A lifecycle worker refreshes the
snapshot in the background, and admin saves request immediate refresh. Admission
reads memory. Startup fails when settings cannot load; subsequent refresh errors
retain the last valid snapshot and emit safe logs, stack traces and metrics.

Request budgets use sharded bounded token buckets with per-operation rate/burst,
verified identity keys and a configurable coarse IP budget before JSON/SQL.
Only idle, fully refilled entries can expire. New keys at capacity share an
overflow budget; tracked admission conservatively inherits outstanding overflow
debt. Rate changes apply on the next access, with elapsed refill under the old
rate. Terminal execution commands have a budget independent of run starts.
All 429 responses carry Retry-After; known bucket waits use rounded-up seconds.

ALTCHA v2 is verified locally with its official Go library, and the browser uses
the official worker implementation. Each proof is action-scoped; exports also
bind to a verified room session. Browser export challenges live inside the room
cookie path. Proofs travel in a header, never a URL. An issued-to-consumed registry
provides atomic single use and bounded storage. Nonexpired records are never
evicted; issuance at capacity returns a bounded retry delay. Unknown and
pre-restart challenges are rejected. Verification uses the stored server challenge,
not submitted work factors. Signing secrets remain startup-only secret files/env.

Only verified admin/delegated contexts and global API management operations are
exempt. Ordinary room Bearer credentials still require proof. Global creation
and export use explicit /manage routes; export rechecks API credentials within
the same read-only repeatable-read snapshot. Revocation after snapshot establishment
does not interrupt an already authorized export. No synthetic room sessions are
created for global export. Administrative actions identify the principal in logs.

This implementation targets one backend process with many goroutines. Replicas
require shared limiter/replay state. Proof computation is probabilistic: work
factors are configurable and reference timings are not deadlines for all devices.
No external verification service, widget interaction tracking or artificial
minimum delay is used. Heavy history budgets require separate workload evidence
and an operator decision; this change adds none.
