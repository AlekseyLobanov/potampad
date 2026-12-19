# Backend boundaries (v1 scaffold)

`cmd/potampad` owns CLI, root logger and DB lifetime; `internal/app` owns Fx
composition. `internal/config` owns typed settings and secret resolution;
`internal/transport` owns HTTP and later WS/SSE. `internal/storage` contains
embedded SQL and driver selection. `internal/webui` serves fallback or bundled
frontend built with `-tags potampad_web`. Public backend has no dependency on
private workspace files or personal tools.

Planned domains: room/access/alias/settings, document/changeset/collaboration,
presence/realtime, history/analytics/export. Keep interfaces with the consumer,
services independent of transport, and `doc.go` per Go package. Business
operations and access enforcement are not implemented. Draft SQL implements the
agreed nine tables; review constraints and transaction tests before M1 release.
SQLite uses WAL, foreign keys, busy timeout, one open connection in this shell;
actual edit transactions will need explicit serialization. PostgreSQL will use
room row locks. Migration paths are under `internal/storage/migrations` so they
can be embedded. M0: cross-language ChangeSet, Unicode, retry, rebase and RTT
fairness. M1: real storage/repository contracts, then product endpoints.
