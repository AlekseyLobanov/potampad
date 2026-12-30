# Deploy PotamPad with Docker

Docker Compose is the recommended deployment method. The product is delivered as
one linux/amd64 image containing the editor, server and database migrator.
For installation, download `compose.yaml` from the source tree at the selected
release Git tag and create an environment file in the same directory.

```dotenv
POTAMPAD_IMAGE=ghcr.io/alekseylobanov/potampad@sha256:<approved-digest>
POTAMPAD_SERVER_PUBLIC_URL=http://localhost:8080
```

Replace the placeholder with the approved release digest from `digest.txt`. Keep the Compose
project name consistent to preserve the named SQLite volume.

```sh
docker compose pull
docker compose up --no-build -d --wait
docker compose ps -a
```

The migration service uses the same image and data volume and must succeed
before the server starts. Open http://localhost:8080. Check readiness with
`docker compose exec potampad /potampad healthcheck`. The process runs as
UID/GID 10001; a bind-mounted data directory must be writable by this identity.

For PostgreSQL and custom settings, use the configuration and secret file
options in [operations](../operations.md). Supply settings to both services.
Expose a public domain through a [TLS reverse proxy](../operations.md#browser-access-and-reverse-proxy)
and set the exact public origin.

## Local development image

Clone the backend and frontend and select clean commits. The backend
[frontend.lock](../../frontend.lock) specifies the release frontend revision.

```sh
git clone https://github.com/AlekseyLobanov/potampad.git
git clone https://github.com/AlekseyLobanov/potampad-frontend.git
cd potampad
git -C ../potampad-frontend checkout --detach "$(cat frontend.lock)"
sh scripts/image.sh private "$PWD" "$PWD/../potampad-frontend" --tag potampad:local
POTAMPAD_IMAGE=potampad:local docker compose up --no-build --pull never -d --wait
```

The build script archives the selected clean Git trees. For an explicit
Compose developer build, use `compose.build.yaml` alongside the installation
file, with both archive directories and their full SHA supplied as environment
variables. Run `docker compose -f compose.yaml -f compose.build.yaml build potampad`,
then start the base Compose file with `--no-build --pull never`. Use the wrapper
for validated source identity.

For offline delivery, save the selected image with `docker save`, transfer
the archive and load it with `docker load`. Use the same image reference in
the target Compose environment and add `--pull never` during startup.

See [upgrade and restore](upgrade.md) before updating any existing deployment.
