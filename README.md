# PotamPad backend

Public Go backend for an anonymous history-first collaborative code editor.
The current repository is an **initial scaffold, not a usable editor**.

## Run independently

Requirements: Go 1.27.1 (inherited template), golangci-lint 2.14.0, Python 3,
GNU Make. PostgreSQL 17 or SQLite (default, pure-Go driver).

```sh
make bootstrap        # first run resolves go.mod/go.sum; review and commit
make fmt
make build
./bin/potampad migrate up --config config.example.toml
./bin/potampad serve --config config.example.toml
```

`/healthz`, `/readyz` (database connectivity only), `/api/v1/capabilities` and a
fallback static page work once dependencies are resolved. Room API returns 501.
Postgres: set `POTAMPAD_DATABASE_DRIVER=postgres` and
`POTAMPAD_DATABASE_DSN` or `POTAMPAD_DATABASE_DSN_FILE` (not both).

The initial Go module is `example.com/potampad/backend`. To select the final
module, use `python3 scripts/set-module-path.py <GO_MODULE_PATH>` and `make tidy`.

## Architecture

Go, Fx, Zap, Cobra, Viper/TOML, Gin, `database/sql`, pgx, modernc SQLite,
Goose. Planned integrations: coder/websocket, UUIDv7 via google/uuid,
Prometheus; Resty only if an outbound HTTP client becomes necessary. Add these
when their actual code lands, not as unused go.mod entries. No Node runtime.

The full v1 contract is developed in stages: room-scoped anonymous sessions,
reviewer capability, server-supplied policy, central revision log with batched
CodeMirror ChangeSets + periodic snapshots, WebSocket and HTTP/SSE fallback,
ephemeral presence, reviewer analytics and portable JSON. See `api/openapi.json`
for the 26 planned endpoints and `docs/architecture.md` for boundaries.

`make check` preserves the source template's lint and coverage policy. Initial
Go lockfile is inherited (new module checksums and graph need `make bootstrap`).
The scaffold has not passed the full Go toolchain/CI yet; do not treat it as a
release. Metrics config is reserved; a metrics endpoint is not wired yet. The license of this new repository must be selected by the owner before
public distribution; no license is silently assigned.
