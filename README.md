# PotamPad

[![CI](https://github.com/AlekseyLobanov/potampad/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/AlekseyLobanov/potampad/actions/workflows/ci.yml)
[![Coverage Status](https://coveralls.io/repos/github/AlekseyLobanov/potampad/badge.svg?branch=master)](https://coveralls.io/github/AlekseyLobanov/potampad?branch=master)
[![License](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](LICENSE)

PotamPad is a self-hosted collaborative code editor with a replayable history.
Create a room, share the participant link and edit together without accounts.
Reviewers can revisit a revision, compare changes and export the session as JSON.
Keep reviewer links private. They grant access to room history.

This is the main project repository. It contains the Go server, database
migrations and HTTP API. The [web editor](https://github.com/AlekseyLobanov/potampad-frontend)
is built separately and can be embedded in the same executable.

## Quick start with Docker Compose

Docker Compose is the recommended deployment method. Install Docker and Compose,
select a [public release](https://github.com/AlekseyLobanov/potampad/releases), and
download `compose.yaml` from the source tree at its Git tag. Set `POTAMPAD_IMAGE`
in the Compose environment file to `ghcr.io/alekseylobanov/potampad@<digest>`,
using the value in the release's `digest.txt`.

```sh
docker compose pull
docker compose up --no-build -d --wait
```

Open [localhost:8080](http://localhost:8080) and create a room. Migrations run
before the server starts. SQLite data stays in a named volume when you run
`docker compose down`.

To build a Docker image from source, follow the
[Docker deployment guide](docs/deploy/README.md), which also covers local
images, offline installation, HTTPS and upgrades. See
[release verification](docs/deploy/verification.md) for image provenance.

## Run your own instance

Use one server process per database. Set `server.public_url` to the browser's
actual origin. For a public deployment, configure HTTPS and WebSocket forwarding
and decide who may create rooms. The example allows public creation.

- [Operations guide](docs/operations.md) covers PostgreSQL, SQLite, migrations,
  reverse proxies, metrics, backups and recovery.
- [Example configuration](config.example.toml) lists server and room settings.
- [OpenAPI contract](api/openapi.json) describes the HTTP API.
- [Architecture](docs/architecture.md) and [design decisions](docs/adr/) explain synchronization and storage.

## Development

For API-only development, run `make build` without the web tag, configure
`config.toml` from `config.example.toml`, then run `./bin/potampad migrate up`
and `./bin/potampad serve`. The root page then links to the API.
For hot reload, follow the [frontend development guide](https://github.com/AlekseyLobanov/potampad-frontend#development).

Run `make check` with Python 3 and golangci-lint 2.14.0 installed. It checks
module files, formatting, lint, race tests, coverage and the build. Every Go
package must reach 70% statement coverage. CI runs both database backends
and sends `coverage.out` to Coveralls. To include PostgreSQL locally, see
[testing both databases](docs/operations.md#test-both-databases).

Use the [load testing guide](docs/load-testing.md) to simulate candidates and
reviewers and collect API and resource measurements.

Report [server or integration issues](https://github.com/AlekseyLobanov/potampad/issues)
here and [editor issues](https://github.com/AlekseyLobanov/potampad-frontend/issues)
in the frontend repository. Omit room content, invite links and credentials.

## License

[GNU AGPL v3.0 only](LICENSE) · [CodeMirror notice](internal/collaboration/LICENSE.codemirror) · [Wordlist attribution](internal/alias/words/NOTICE.md)
