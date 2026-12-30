# Deploy PotamPad with Docker

One container serves the editor and API. Choose one of the two methods below.
Both use SQLite and publish port 8080 on the Docker host's loopback interface.
They use different volumes. Run only one server per database.

## Docker Compose

Start in an empty directory with Git, Docker BuildKit and Compose installed.
The first build needs access to Docker Hub, GitHub, npm and Go modules.
The [frontend.lock](../../frontend.lock) pins the editor commit. The build script validates both source trees.

```sh
git clone https://github.com/AlekseyLobanov/potampad.git
cd potampad
git clone https://github.com/AlekseyLobanov/potampad-frontend.git ../potampad-frontend
git -C ../potampad-frontend checkout --detach "$(cat frontend.lock)"
sh scripts/image.sh private "$PWD" "$PWD/../potampad-frontend" --tag potampad:local
docker compose run --rm potampad migrate up
docker compose up -d
docker compose logs --tail=30 potampad
```

Open [localhost:8080](http://localhost:8080) on the host. Check
[readiness](http://localhost:8080/readyz) if the editor doesn't load.
`docker compose down` keeps the data. **Adding `-v` deletes the volume.**
Keep the same Compose project name across upgrades so Compose finds the volume.

## Plain Docker

From the cloned backend repository, run the following instead of Compose.

```sh
sh scripts/image.sh private "$PWD" "$PWD/../potampad-frontend" --tag potampad:local
docker volume create potampad-data
docker run --rm -v potampad-data:/data potampad:local migrate up
docker run -d --name potampad --restart unless-stopped --stop-timeout 20 \
  -p 127.0.0.1:8080:8080 -v potampad-data:/data potampad:local
curl -fsS --retry 10 --retry-connrefused http://localhost:8080/readyz
```

Use `docker logs potampad` for diagnostics. Stop with `docker stop potampad`.
The process runs as UID 10001. A bind mount in place of the named volume
must let that UID write to the directory and SQLite files.

## Build once and transfer the image

For a server with the same CPU architecture, build from a clean checkout on
your workstation. Tag the image with the backend revision.

```sh
export POTAMPAD_IMAGE=potampad:$(git rev-parse --short=12 HEAD)
sh scripts/image.sh private "$PWD" "$PWD/../potampad-frontend" --tag "$POTAMPAD_IMAGE"
docker save -o potampad.tar "$POTAMPAD_IMAGE"
printf 'POTAMPAD_IMAGE=%s\n' "$POTAMPAD_IMAGE" > image.env
```

Copy `potampad.tar`, `image.env` and [compose.yaml](../../compose.yaml) to a
dedicated directory on the server. For a fresh install in that directory, run

```sh
docker load -i potampad.tar
cp image.env .env
docker compose run --rm --pull never potampad migrate up
docker compose up -d --no-build --pull never
```

The archive contains the application only. Keep the server's data and settings
separate. For upgrades, change only `POTAMPAD_IMAGE` in the existing `.env`.

## Serve a public domain

Before exposing the service, put a TLS reverse proxy on the same host and
forward requests to `127.0.0.1:8080`. Follow the
[proxy example](../operations.md#browser-access-and-reverse-proxy) for WebSockets
and streaming. Set the exact browser origin in the Compose project's `.env`
and run `docker compose up -d` to apply it.

```dotenv
POTAMPAD_SERVER_PUBLIC_URL=https://pad.example.org
```

For plain Docker, pass the same setting with `-e` to `docker run`.
Anyone who can reach the app can create rooms by default. Review
[creation and admin settings](../../config.example.toml) before opening access.
For custom settings, mount a read-only TOML file at `/config.toml` for both
migration and server commands. Explicit TOML fields override environment
variables. Keep secrets outside the image.

## Upgrade safely

1. Build or load the next image. Keep the previous image tag for recovery.
2. Stop the server with `docker compose stop` and take a
   [verified backup](../operations.md#backup-and-restore).
3. Select the new image, run `docker compose run --rm potampad migrate up`
   and continue only if it succeeds.
4. Run `docker compose up -d` and check `/readyz`. For transferred images,
   use the flags shown above to avoid pulling or building.

For plain Docker, stop and remove the old container with `docker stop potampad`
and `docker rm potampad`, keeping the volume. Back up the data and repeat
both `docker run` commands with the new tag. If a rollback requires the
previous schema, restore the matching backup before starting the old image.
