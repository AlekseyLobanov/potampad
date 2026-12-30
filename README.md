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

Install Git and Docker with BuildKit and Compose. The build downloads a pinned
revision of the web editor and embeds it in the server.

```sh
git clone https://github.com/AlekseyLobanov/potampad.git
cd potampad
docker compose build
docker compose run --rm potampad migrate up
docker compose up -d
```

Open [localhost:8080](http://localhost:8080) and create a room. Only the local
host can reach the published port. SQLite data stays in a named volume when
you run `docker compose down`.

See the [Docker deployment guide](docs/deploy/README.md) for plain Docker,
moving an image to another host, HTTPS and upgrades.

## Build locally without Docker

For a fresh local build, install Git, GNU Make, Go 1.27.5 and Node.js 22.12+
with npm. Run these commands from an empty directory.

```sh
git clone https://github.com/AlekseyLobanov/potampad.git
git clone https://github.com/AlekseyLobanov/potampad-frontend.git
cd potampad-frontend
npm ci
npm run build
cd ../potampad
cp -R ../potampad-frontend/dist internal/webui/
make build BUILD_TAGS=potampad_web

sed 's/0.0.0.0:8080/127.0.0.1:8080/' config.example.toml > config.toml
./bin/potampad migrate up
./bin/potampad serve
```

Open [localhost:8080](http://localhost:8080) and create a room. Try its
participant link in a private window to see the other side of the session.
The example uses SQLite in `./data/`. Node.js is only needed at build time.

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

For API-only development, run `make build` without the web tag and use the same
migration and server commands. The root page then links to the API.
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
