# Deploy PotamPad with Docker Compose

Use the [quick start](../../README.md#quick-start-with-docker-compose) for a
new SQLite instance. One Linux/amd64 image includes the editor, server and
migrator. For existing data, read [upgrade and restore](upgrade.md) first.

## Select a release

Choose a [release](https://github.com/AlekseyLobanov/potampad/releases).
Download `compose.yaml` from its Git tag and `digest.txt` from the same
release. Use a dedicated directory outside your source checkout. The full
image reference in the release notes goes into `.env` next to `compose.yaml`.
For [v0.1.0](https://github.com/AlekseyLobanov/potampad/releases/tag/v0.1.0)
the files are [Compose](https://raw.githubusercontent.com/AlekseyLobanov/potampad/v0.1.0/compose.yaml)
and [digest.txt](https://github.com/AlekseyLobanov/potampad/releases/download/v0.1.0/digest.txt).

```dotenv
POTAMPAD_IMAGE=ghcr.io/alekseylobanov/potampad@sha256:b9d03a30329f32e8ce69d7cde3ae6a80a55e187a9513505bafce54a88fa1a50a
POTAMPAD_SERVER_PUBLIC_URL=http://localhost:8080
POTAMPAD_BIND_ADDRESS=127.0.0.1
POTAMPAD_PORT=8080
```

Keep the same project name to reuse the SQLite volume. The process runs as
UID/GID 10001. A bind-mounted data directory must be writable by that user.
For local access on another port, change both the port and the browser URL.
For remote access, configure the [TLS proxy](../operations.md#browser-access-and-reverse-proxy)
and set the exact public origin, including any nonstandard port.

Compose uses `.env` for substitution. The base file reads the four values
above. To pass additional settings into the containers, add them to both
services through an override file. Set up any overrides **before** first startup.

## Administrator access

Save [compose.admin.yaml](compose.admin.yaml) alongside `compose.yaml`.
This example disables public room creation and reads the administrator token
from `./secrets/admin_token`. Supply a long, random token in that file and
keep the directory outside Git. To allow public creation while retaining
administration, remove the public creation setting from the override.

For a new SQLite installation with administration, use the following files.

```sh
docker compose -f compose.yaml -f compose.admin.yaml config --quiet
docker compose -f compose.yaml -f compose.admin.yaml pull
docker compose -f compose.yaml -f compose.admin.yaml up --no-build -d --wait
```

Visit `/admin` on the configured origin. See [administrator access](../operations.md#administrator-access)
for settings precedence. Use the same file list for later Compose commands.

## History signing with Docker secrets

Generate the key as described in [history signing](../operations.md#history-signing).
Save the private PEM to `./secrets/history-signing.pem` in the deployment
folder. Keep the file readable by container UID 10001, with appropriately
restricted access on the host. Use an override such as the following in
addition to the base Compose file and other deployment overrides.

```yaml
x-history-signing: &history-signing
  environment:
    POTAMPAD_HISTORY_SIGNING_ENABLED: "true"
    POTAMPAD_HISTORY_SIGNING_PRIVATE_KEY_FILE: /run/secrets/history_signing_key
  secrets:
    - history_signing_key

services:
  migrate: *history-signing
  potampad: *history-signing

secrets:
  history_signing_key:
    file: ./secrets/history-signing.pem
```

Save as `compose.history-signing.yaml` and use the same Compose file list for
configuration checks, migration and restart. For example:

```sh
docker compose -f compose.yaml -f compose.history-signing.yaml config --quiet
docker compose -f compose.yaml -f compose.history-signing.yaml run --rm --no-deps potampad config validate
```

To verify files signed by a previous key or another explicitly trusted
installation, store its public Ed25519 PEM in the deployment folder, for example
`./secrets/history-previous-public.pem`. Extend the signing override by adding
the following entry to the shared `environment` and `secrets` sections:

```yaml
x-history-signing: &history-signing
  environment:
    POTAMPAD_HISTORY_SIGNING_ENABLED: "true"
    POTAMPAD_HISTORY_SIGNING_PRIVATE_KEY_FILE: /run/secrets/history_signing_key
    POTAMPAD_HISTORY_SIGNING_TRUSTED_PUBLIC_KEY_FILES: /run/secrets/history_previous_public
  secrets:
    - history_signing_key
    - history_previous_public

services:
  migrate: *history-signing
  potampad: *history-signing

secrets:
  history_signing_key:
    file: ./secrets/history-signing.pem
  history_previous_public:
    file: ./secrets/history-previous-public.pem
```

For multiple public keys, declare each secret and list their container paths
separated by commas. The active signing key's public key is automatically
trusted. A verification-only deployment can omit the private key and use
`POTAMPAD_HISTORY_SIGNING_ENABLED: "false"` with the trusted public key paths.
Apply the same trust configuration to every replica and restart the service.
The viewer receives the trusted public keys automatically. Obtain an updated
autonomous HTML at `/history-viewer.html` after changing the trusted set.
Do not place private PEM contents in Compose YAML, images, environment variables or
logs. If using a remote Docker daemon, the files must be available to the
configured daemon and Compose mechanism.

## PostgreSQL

For a new installation using an existing PostgreSQL server, save
[compose.postgres.yaml](compose.postgres.yaml) alongside the base file.
Provide a DSN in `./secrets/postgres_dsn` for a database reachable from the
containers. Use a database role that can run migrations. Changing drivers
does not transfer records from SQLite.

For both overrides, make the secret files readable by UID 10001 inside
the containers and restrict access on the host. File-based Compose secrets
can retain host permissions. Do not set a secret and its `_FILE` value in
the same configuration source. With a remote daemon, verify that file mounts
resolve on the daemon host.

The example below combines PostgreSQL with public creation disabled.
Run these commands in the same shell.

```sh
pp_compose() {
  docker compose -f compose.yaml -f compose.admin.yaml -f compose.postgres.yaml "$@"
}
pp_compose config --quiet
pp_compose pull
pp_compose run --rm --no-deps potampad config validate
pp_compose up --no-build -d --wait
pp_compose ps -a
pp_compose exec potampad /potampad healthcheck
pp_compose exec potampad /potampad version --json
```

Check that migrations completed, the server reports readiness and the
creation policy matches your intent. When diagnosing an error, inspect
`pp_compose logs migrate potampad` locally. See [operations](../operations.md)
for database connections, metrics and backups.

## Offline installation

On a connected Linux/amd64 system, [verify the selected image](verification.md).
In the deployment directory, save a local tag for the exact image and
record its image ID. The example uses an existing `digest.txt` from that release.

```sh
(
  set -eu
  image="ghcr.io/alekseylobanov/potampad@$(cat digest.txt)"
  docker pull "$image"
  id=$(docker image inspect --format '{{.Id}}' "$image")
  docker tag "$id" "potampad:offline-${id#sha256:}"
  docker image save -o potampad.tar "potampad:offline-${id#sha256:}"
  printf '%s\n' "$id" > image-id.txt
  sha256sum potampad.tar > potampad.tar.sha256
)
```

Transfer the archive, checksum, image ID, release digest and matching Compose
files through a trusted channel. On the destination, check the archive and
the local tag. The local image ID and registry index digest identify different
objects. Keep both records.

```sh
(
  set -eu
  sha256sum --check potampad.tar.sha256
  docker image load -i potampad.tar
  id=$(cat image-id.txt)
  local_image="potampad:offline-${id#sha256:}"
  test "$(docker image inspect --format '{{.Id}}' "$local_image")" = "$id"
  printf 'POTAMPAD_IMAGE=%s\n' "$local_image"
)
```

Copy the printed line into the target `.env`, keeping the other settings.
For a new base installation run `docker compose up --no-build --pull never -d --wait`.
Include all configured overrides when used. Verify the version and both source
revisions after startup.

## Local development image

Install Git, Docker with Buildx and a POSIX shell. Clone the backend and frontend and select clean commits. The backend
[frontend.lock](../../frontend.lock) specifies the release frontend revision.

```sh
git clone https://github.com/AlekseyLobanov/potampad.git
git clone https://github.com/AlekseyLobanov/potampad-frontend.git
cd potampad
git -C ../potampad-frontend checkout --detach "$(cat frontend.lock)"
sh scripts/image.sh private "$PWD" "$PWD/../potampad-frontend" --tag potampad:local
POTAMPAD_IMAGE=potampad:local docker compose up --no-build --pull never -d --wait
```

The build script archives the selected clean Git trees. The `private` argument selects an unversioned local build. For an explicit
Compose developer build, use `compose.build.yaml` alongside the installation
file, with both archive directories and their full SHA supplied as environment
variables. Set `POTAMPAD_IMAGE=potampad:local` in the Compose environment. Run `docker compose -f compose.yaml -f compose.build.yaml build potampad`,
then start the base Compose file with `--no-build --pull never`. Use the wrapper
for validated source identity.
