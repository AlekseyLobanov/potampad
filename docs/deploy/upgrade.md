# Upgrade and restore

Keep a record of the running image reference, product version and both source
revisions. Obtain the proposed image digest from the approved release and
read its migration and rollback notes before changing the deployment.

## Keep the deployment configuration

Use the original project directory, project name, environment file and **same
ordered Compose files** for every step, including rollback. Compose does not
automatically load the named admin and PostgreSQL files from the
[installation guide](README.md#postgresql). Omitting them can start the server
with SQLite and public room creation enabled.

In the same shell, define `pp_compose` for the installation you actually run.
This example is for PostgreSQL with administrator access. For the base SQLite
installation use `pp_compose() { docker compose "$@"; }` instead. If you use
other overrides or a custom project name, preserve those arguments too.

```sh
pp_compose() {
  docker compose -f compose.yaml -f compose.admin.yaml -f compose.postgres.yaml "$@"
}
pp_compose config --quiet
pp_compose ps -a
```

Confirm the project and check `pp_compose config` locally before stopping
anything. Verify the database driver, volume, secret mounts, public origin
and creation policy for both services. Keep the output private.

## Upgrade

1. Pull the proposed image by digest. Keep the previous image locally.
2. Run `pp_compose stop potampad` and take a database backup. For a named SQLite volume,
   follow [the procedure below](#sqlite-named-volume). For PostgreSQL, see
   [operations](../operations.md#backup-and-restore). Verify restoration into
   a separate instance before risking the original data.
3. Set `POTAMPAD_IMAGE` in the existing Compose environment file.
4. Recheck `pp_compose config` and confirm only the intended settings changed.
   Run `pp_compose up --no-build -d --wait`. Compose runs the new image's
   migration service before starting the application. Check the exit status
   with `pp_compose ps -a`. Migration failure blocks startup.
5. Check readiness, the displayed version and revisions, and existing room
   documents and history. Restart the service and verify persistence.

If migration failed, keep the application stopped, inspect the migration logs
and resolve the cause. Retrying migration is supported. Preserve the backup
and the failed database until recovery is verified.

If the release notes explicitly permit the previous binary on the current
schema, select its exact image and repeat the Compose startup. Otherwise,
restore the pre-upgrade backup into a fresh volume or database and use the
previous binary. Keep the original data and backup until recovery is accepted.
Do not use destructive Compose volume removal as part of normal rollback.

## SQLite named volume

The following example assumes the base SQLite Compose file with one named
data volume. For custom deployments include the same configuration, secrets
and service overrides in both backup and recovery. Confirm you have the right
project, current image and database before stopping the application.

Use a trusted maintenance image with tar. The example uses `debian:trixie-slim`.
The archive streams to the client even when Docker runs on another host.
Keep the application stopped while copying the entire directory, including
any WAL files. A failed command leaves the server stopped for inspection.

```sh
(
  set -eu
  umask 077
  container=$(pp_compose ps -a -q potampad)
  test -n "$container"
  volume=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}' "$container")
  test -n "$volume"
  docker volume inspect "$volume" --format '{{.Name}}'
  backup=$(mktemp -d ./potampad-backup.XXXXXXXX)
  printf 'Backup directory: %s\n' "$backup"
  pp_compose stop potampad
  docker run --rm -v "$volume:/data:ro" debian:trixie-slim \
    tar -C /data -cf - . > "$backup/data.tar"
  tar -tf "$backup/data.tar" > "$backup/entries.txt"
  grep -Fx './potampad.db' "$backup/entries.txt"
  printf 'Archive path: %s/data.tar\n' "$backup"
)
```

Listing the archive and checking the default database filename are preliminary
checks. Verify the restored data before upgrading. Copy the completed
archive to protected storage. Test restoration with the **original** image and
a fresh volume before upgrading. Save the following as `compose.restore.yaml`
beside the original Compose file.

```yaml
volumes:
  data:
    external: true
    name: ${RESTORE_VOLUME:?Set the new restore volume name}
```

The restore command below is for the base SQLite installation. If you used
additional SQLite configuration files, insert their `-f` arguments before
`-f compose.restore.yaml` in `restore_compose`. Inspect the resolved mounts
first. The test project must use only the fresh restore volume for `/data`.

Run from the original directory. Enter the archive path printed above when
prompted. Use a free loopback port and keep the original `POTAMPAD_IMAGE`.
An automatically named Docker volume avoids reusing data from a previous test.

```sh
(
  set -eu
  printf 'Archive path: '
  read -r archive
  test -s "$archive"
  RESTORE_VOLUME=$(docker volume create)
  export RESTORE_VOLUME
  project="restore-$(printf '%.12s' "$RESTORE_VOLUME")"
  printf 'Restore volume: %s\nTest project: %s\n' "$RESTORE_VOLUME" "$project"
  docker run --rm -i -v "$RESTORE_VOLUME:/data" debian:trixie-slim \
    tar -C /data -xpf - < "$archive"
  export POTAMPAD_BIND_ADDRESS=127.0.0.1 POTAMPAD_PORT=18080
  export POTAMPAD_SERVER_PUBLIC_URL=http://localhost:18080
  restore_compose() {
    docker compose -p "$project" -f compose.yaml -f compose.restore.yaml "$@"
  }
  restore_compose config
  printf 'Confirm the isolated test volume and port above. Type yes to start: '
  read -r answer
  test "$answer" = yes
  restore_compose up --no-build --pull never -d --wait
  restore_compose exec potampad /potampad healthcheck
  restore_compose exec potampad /potampad version --json
)
```

Check ownership (UID/GID 10001), existing documents, history and settings on
[localhost:18080](http://localhost:18080) on the Docker host. Record the test
project and volume names. Stop the test project after inspection. Keep the
verified backup and original volume until recovery is complete. For PostgreSQL
use the [database backup procedure](../operations.md#backup-and-restore).
