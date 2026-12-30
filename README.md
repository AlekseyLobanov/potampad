# PotamPad

[![CI](https://github.com/AlekseyLobanov/potampad/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/AlekseyLobanov/potampad/actions/workflows/ci.yml)
[![Coverage Status](https://coveralls.io/repos/github/AlekseyLobanov/potampad/badge.svg?branch=master)](https://coveralls.io/github/AlekseyLobanov/potampad?branch=master)
[![License](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](LICENSE)

PotamPad is a self-hosted code editor for interviews, pair programming and classes.
Share a room link to edit together without accounts. Reviewers can replay edits,
compare revisions and see which code produced each run.

**[Try PotamPad online](https://code.ld.likemath.me/)** · [Host your own instance](#quick-start-with-docker-compose) · [User guide](docs/usage.md)

The public demo needs no installation. Use sample code and keep credentials,
personal information and confidential work out of demo rooms.

![Two people editing Python, with a reviewer note, a timeline of revisions and the output of a run](docs/images/potampad-session.png)

## Quick start with Docker Compose

The recommended installation uses one Linux/amd64 image with the Go server,
[web editor](https://github.com/AlekseyLobanov/potampad-frontend) and database
migrator. You only need Docker with Compose and curl for a local SQLite instance.

For a **new installation**, open a POSIX shell in an empty directory.
This example uses [v0.1.0](https://github.com/AlekseyLobanov/potampad/releases/tag/v0.1.0).
To select another [release](https://github.com/AlekseyLobanov/potampad/releases),
change `tag`. For an existing installation, follow the [upgrade guide](docs/deploy/upgrade.md).

```sh
(
  set -eu
  tag=v0.1.0
  curl -fsSLo compose.yaml "https://raw.githubusercontent.com/AlekseyLobanov/potampad/$tag/compose.yaml"
  curl -fsSLo digest.txt "https://github.com/AlekseyLobanov/potampad/releases/download/$tag/digest.txt"
  digest=$(cat digest.txt)
  printf '%s\n' "$digest" | grep -Exq 'sha256:[0-9a-f]{64}'
  printf 'POTAMPAD_IMAGE=ghcr.io/alekseylobanov/potampad@%s\n' "$digest" > .env
  docker compose config --quiet
  docker compose pull
  docker compose up --no-build -d --wait
  docker compose ps -a
)
```

The `migrate` service should exit with code 0 and `potampad` should be healthy.
Open [localhost:8080](http://localhost:8080). If startup fails, check
`docker compose logs migrate potampad` and the [diagnostics guide](docs/health.md).

Use `docker compose down` to stop. SQLite data stays in a named volume.
Keep the same Compose project name when starting again.

## Try a session

1. Enter a display name and choose **Create room**.
2. Save the **Reviewer link** privately. Open the **Participant link** in a
   private window on the same computer and join under a second name.
3. Edit the code as the participant. Open **History** in the reviewer window
   and inspect a revision while the other person keeps editing.
4. To try Python, enable **Code execution** under **Room actions** as the
   reviewer. Run `print("Hello")` as the participant and find the run in **History**.

## What you can do

- **Interviews** — follow live cursors, mark a revision with a note and replay
  the session later. Export the history as JSON.
- **Pair programming** — work in the same document, run Python or Go in the
  browser when enabled, and compare the output with an earlier run.
- **Classes** — create groups of rooms, set time limits, share scoped review
  links and download work from multiple rooms in one archive.

See the [user guide](docs/usage.md) for permissions, review and classroom workflows.

## Run your own instance

The default Compose file binds to loopback. Before inviting remote users,
configure HTTPS, WebSocket forwarding and the exact public origin. Decide who
may create rooms and restrict access to metrics. Run one server per database.

- [Deployment](docs/deploy/README.md) — SQLite, PostgreSQL, administrator access, offline installation and source builds.
- [Operations](docs/operations.md) — [configuration](config.example.toml), proxies, monitoring and backups.
- [Releases](https://github.com/AlekseyLobanov/potampad/releases) — [verify a build](docs/deploy/verification.md) or [upgrade and restore](docs/deploy/upgrade.md).

## Development

Start with [how an edit travels through the server](docs/architecture.md),
the [design decisions](docs/adr/README.md) and the [HTTP API](api/README.md).
For hot reload, follow [frontend development](https://github.com/AlekseyLobanov/potampad-frontend#development).

For API-only development, install Go 1.27.5 and GNU Make. In a fresh checkout,
run `make build`, copy `config.example.toml` to `config.toml` and set
`server.listen` to `127.0.0.1:8080`. Run `./bin/potampad migrate up` and
`./bin/potampad serve`. This build serves an API landing page and has an empty
runtime catalog. Use the [embedded build](docs/deploy/README.md#local-development-image)
to test the complete product.

## Contributing and support

Run `make check` with Python 3 and golangci-lint 2.14.0 installed. It checks
module files, formatting, lint, race tests, coverage and the build. Each Go
package must reach 70% statement coverage. CI tests both databases and reports
coverage to Coveralls. See [database tests](docs/operations.md#test-both-databases)
and [load testing](docs/load-testing.md).

Report [server or integration issues](https://github.com/AlekseyLobanov/potampad/issues)
here and [editor issues](https://github.com/AlekseyLobanov/potampad-frontend/issues)
in the frontend repository. Include the version or both source revisions.
Omit room content, links, credentials and private configuration.

## License

[GNU AGPL v3.0 only](LICENSE) · [CodeMirror notice](internal/collaboration/LICENSE.codemirror) · [Wordlist attribution](internal/alias/words/NOTICE.md)
