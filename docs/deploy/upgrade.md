# Upgrade and restore

Keep a record of the running image reference, product version and both source
revisions. Obtain the proposed image digest from the approved release and
read its migration and rollback notes before changing the deployment.

1. Pull the proposed image by digest. Keep the previous image locally.
2. Stop the application and take a database backup using the procedure in
   [operations](../operations.md#backup-and-restore). Verify restoration into
   a separate instance before risking the original data.
3. Set `POTAMPAD_IMAGE` in the existing Compose environment file.
4. Run `docker compose up --no-build -d --wait`. Compose runs the new image's
   migration service before starting the application. Check the exit status
   with `docker compose ps -a`. Migration failure blocks startup.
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

The Distroless application image contains the server and migrator. For a
stopped SQLite deployment, use a trusted maintenance image to archive the
whole data volume, including any WAL files. Confirm the exact volume name
from the Compose project before proceeding. The following example streams
the archive through the Docker CLI, including with a remote daemon.

```sh
docker compose stop potampad
umask 077
docker run --rm -v <existing-volume>:/data:ro debian:trixie-slim \
  tar -C /data -cf - . > potampad-data.tar
docker volume create potampad-restore-test
docker run --rm -i -v potampad-restore-test:/data debian:trixie-slim \
  tar -C /data -xpf - < potampad-data.tar
```

Substitute the existing volume name, and choose a new unique restore volume.
Preserve UID/GID 10001 and file permissions. Point an isolated Compose
project at that volume using a volume override with `external: true` and
the explicit volume name. Use a different bind port. Verify room contents,
history and readiness on the restored instance before upgrading.
