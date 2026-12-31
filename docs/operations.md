# Operating PotamPad

Use the single executable with embedded web assets for deployment. Start one
PotamPad process per database. Use PostgreSQL for a managed deployment or a
local persistent filesystem for SQLite. The PostgreSQL pool defaults to 24
connections. Set `database.postgres_max_connections` to fit the server budget
while leaving capacity for backups and monitoring. Keep the SQLite database and its WAL
and SHM files on the same local filesystem.

For a ready-made image, start with [Docker Compose](deploy/README.md).
The commands below assume the executable is on your PATH.

## Configure and start

Create a deployment TOML file using [config.example.toml](../config.example.toml)
as a reference. Use secret files or environment variables for the PostgreSQL
DSN and administrator token. Give the running service access to these files
and restrict access to the backups.

Run migrations as a separate step before starting the server.

```sh
potampad config validate --config /etc/potampad/config.toml
potampad migrate check --config /etc/potampad/config.toml
potampad migrate up --config /etc/potampad/config.toml
potampad serve --config /etc/potampad/config.toml
```

`migrate check` reports the database driver, current schema version, and
embedded migrations with their applied or pending state. It reads the database
without running migrations or creating a missing SQLite database.

`migrate up` applies all pending migrations. For a version shown by
`migrate check`, use `migrate up <version>` to apply migrations through that
version, or `migrate down <version>` to roll back newer migrations while keeping
that version applied. `migrate down` rolls back the latest applied migration,
and `migrate down 0` rolls back all applied migrations. Rollbacks can remove
application data.

With a container, mount a persistent local volume at `/data` for SQLite and give
UID 10001 write permission. Run `migrate up` against the same data volume and
configuration used by `serve`. Terminate gracefully with SIGTERM and allow at
least 10 seconds for shutdown.

## History signing

History signing is off by default. Existing installations produce unsigned
history and Classroom exports until an operator explicitly enables signing.
Generate an installation-specific Ed25519 key once in a protected directory.
The private file must be readable by the service account only (or by the service
and an authorized operator group). Keep it outside source control and build
contexts. The following commands use OpenSSL and create a PKCS#8 private PEM
and a PKIX public PEM.

```sh
umask 077
openssl genpkey -algorithm ED25519 -out history-signing.pem
openssl pkey -in history-signing.pem -pubout -out history-signing-public.pem
```

Set the paths in the installation configuration and restart all processes.

```toml
[history_signing]
enabled = true
private_key_file = "/etc/potampad/secrets/history-signing.pem"
trusted_public_key_files = ["/etc/potampad/keys/history-previous-public.pem"]
```

The optional public PEM above is an example of a previous signing key; omit the
entry or use an empty list for a new installation. A public key from another
installation can be added here after its provenance is confirmed. No private
key from that installation is needed for verification.

Equivalent environment variables are `POTAMPAD_HISTORY_SIGNING_ENABLED`,
`POTAMPAD_HISTORY_SIGNING_PRIVATE_KEY_FILE` and
`POTAMPAD_HISTORY_SIGNING_TRUSTED_PUBLIC_KEY_FILES`. The last is a comma-separated
list of public PEM file paths when set via the environment. The active public
key is derived automatically. Explicit TOML takes precedence over environment
fallbacks. A missing, invalid or unreadable configured key or a mismatched
enable flag causes startup/configuration validation to fail. The server never
generates a replacement key automatically. Replicas of the installation need
the same active key and trusted public-key list.

Store an encrypted backup of the private PEM and deployment configuration in
an operator-controlled secret store. Retain the old public PEMs separately
for verification. Before rotating, distribute the new public key to all
installation viewers via `trusted_public_key_files` alongside the existing
active key. After distributing updated viewer copies, switch every replica to
the new private PEM and keep the previous public PEM in the trusted list. To
stop signing while retaining verification, remove the private key path and
disable signing, keeping the desired public PEM list. Remove a compromised
public key from the list to revoke trust. Users of earlier standalone copies
must obtain updated copies from `/history-viewer.html` to see the new trust set.

The viewer is available at `/history`. Download its standalone HTML from
`/history-viewer.html` before going offline. Both use the installation's trusted
public keys. Obtain viewer copies separately from an authenticated installation
origin (normally HTTPS). If the browser lacks Ed25519 Web Crypto verification,
local history replay remains available. A signature attests to the installation
that issued the file and to its byte integrity. It cannot identify a person
behind a display name or keep the history confidential. Consult the
[signature profile](../api/history.md#signature-profile-v1) for independent
verification and the [Compose procedure](deploy/README.md#history-signing-with-docker-secrets)
for containers.

## Administrator access

Set `admin.token_file` to the path of a protected file containing a strong
random token. Make it readable by the service account. Restart the server,
open `/admin` on the configured origin and sign in with that token. Keep
the token out of URLs and logs. See the [Compose examples](deploy/README.md#administrator-access)
for file mounts and the setting that restricts room creation.

To disable public creation, configure the administrator token first.
For settings that support overrides, saved administrative values take
precedence over explicit TOML, then environment variables, then defaults.
Reset a saved override to inherit configuration again. Review the effective
settings after a change. Room policy changes apply to new rooms.

## Browser access and reverse proxy

Use HTTP on localhost or a loopback address for local development. For clients
on a LAN or the public internet, terminate HTTPS using a certificate trusted
by those clients. Set `server.public_url` to the canonical HTTPS origin,
including the port when it differs from 443. Browser session cookies are Secure
by default.
Set an explicit `server.trusted_proxies` list of proxy addresses or CIDRs when
forwarded client addresses are needed for rate limiting. Restrict direct access
to the backend listener. Origin checks use `server.public_url`.

For a trusted LAN deployment that explicitly accepts unencrypted traffic, set
`server.allow_insecure_http = true` (or `POTAMPAD_SERVER_ALLOW_INSECURE_HTTP=true`
when absent from TOML) and set `server.public_url` to the canonical HTTP origin.
The default is false. Startup logs a warning whenever the flag is enabled.
For an HTTP origin with this flag enabled, browser session cookies omit Secure;
HttpOnly, SameSite and Origin/CSRF checks remain in effect. HTTPS origins retain
Secure cookies even with the flag enabled. The setting affects all browser
sessions, including administrative review. The HTTP connection exposes admin
tokens, sessions and room data to the network. Browser code execution (Python
and Go) continues to check runtime and dataset SHA-256 digests using WebAssembly
on HTTP. Proof-of-work verification for public
creation and exports requires a secure browser context. Disable both
`protection.pow.create_enabled` and `protection.pow.export_enabled` in TOML/env
and stored administrator settings before switching to LAN HTTP. The settings
page and configuration validation explain the HTTPS prerequisite. When returning
to HTTPS, set the flag back to false, configure the HTTPS origin, close the plain HTTP
listener to clients, and rotate the admin token. Have browser users clear cookies
for the old HTTP deployment and sign in or join again. Previously issued room
sessions can remain valid until revoked or expired.

Example NGINX configuration inside the TLS virtual host. Set the certificate
and server name for the deployment. Put the map in the `http` block and the
locations in the public TLS `server` block. The example reserves metrics
and readiness for internal monitoring. Match the first location to your
configured `metrics.path` and scrape the backend over a trusted connection.

```nginx
map $http_upgrade $potampad_connection {
    default upgrade;
    '' close;
}

location = /metrics { return 404; }
location = /readyz { return 404; }

location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $potampad_connection;
    proxy_buffering off;
    proxy_read_timeout 75s;
}
```

## Health and metrics

Check that external requests to the configured metrics path and `/readyz`
return 404 with the example above. Verify the internal probes separately.

Observe `/healthz` for process liveness and `/readyz` for traffic readiness.
See [Instance health and readiness](health.md) for diagnostic endpoints,
verbose configuration and status interpretation. Set the proxy rules so only
operators and monitoring clients can
reach the configured scrape path. The default is `/metrics`. To configure
another static path, set `metrics.path` in TOML or use
`POTAMPAD_METRICS_PATH` when the TOML value is absent. API, health and UI
paths are reserved. Configure the scraper and proxy with the same path.
Set `metrics.enabled = false` to disable scraping, browser reporting and the
embedded dashboard's metric collection. The Administration Info tab remains
available and displays instance health and collection status.

### History and retention

The exporter is also the source of the embedded dashboard. History is collected
once per interval in the backend process and is available to authenticated
administrators independently of open browser tabs. Configure the history at
startup.

```toml
[metrics.history]
enabled = true
sample_interval = "5s"
retention = "6h"
max_memory = "3MB"
```

The corresponding environment variables are `POTAMPAD_METRICS_HISTORY_ENABLED`,
`POTAMPAD_METRICS_HISTORY_SAMPLE_INTERVAL`,
`POTAMPAD_METRICS_HISTORY_RETENTION`, and `POTAMPAD_METRICS_HISTORY_MAX_MEMORY`.
Memory size strings accept decimal and binary units, including `KB`, `MB`,
`GB`, `KiB`, `MiB`, and `GiB`. History evicts older snapshots once either the
age or retained numeric buffer memory limit is reached. The exporter catalogue
is shared with current metrics and has bounded labels. All history is lost on
process restart. `metrics.history.enabled = false` disables history while
retaining scrape and current values. Restart the backend to change these
settings. The read-only configuration appears in Administration Settings.

### Reading the dashboard

The dashboard exposes process uptime, CPU time, resident memory, Go heap,
goroutines and GC. CPU percentage refers to a single core. Local disk space
is measured for the application data volume. These are process and local
filesystem observations. The database readiness probe is cached, and database
size is measured once per five minutes. SQLite reads the main and WAL file
sizes. PostgreSQL calls `pg_database_size(current_database())` with a bounded
execution timeout. The last successful measurement timestamp indicates freshness.
The connection pool includes open, idle, in-use, max and wait statistics.
Storage operation counters and histograms measure complete operations (write,
read, bootstrap, history, export, create and join), including transaction
cleanup, with bounded success/rejected/error outcomes.

HTTP counters use fixed route groups and status classes. Ordinary request
latency excludes established WebSocket and SSE stream lifetimes. Their
handshake is counted when opened. Active streams and payload byte counts
are emitted by transport. HTTP byte totals measure actual body bytes read
and written, WebSocket byte totals measure message payloads and SSE byte totals
measure serialized events and heartbeats. They exclude transport framing and
TLS/TCP overhead. SSE/WS payloads are counted once. Rates are calculated from
counter deltas. Presence counts live clients and participants deduplicated
within each room, without collecting identifying labels.

`potampad_batches_total` distinguishes `committed`, `duplicate` and
`rejected` outcomes. Rejections carry a bounded `reason` label. The batch
histogram measures the server's service call by transport, including
preparation, storage and receipt lookup. The replay histogram measures
nonempty HTTP sync pages and WS/SSE catch-up through the initial journal
head. Export duration includes writing the response. SQLite busy counts
errors surfaced by the batch service. Pool metrics expose in-use
connections, the configured limit, wait count and cumulative wait time.

Browser reports aggregate best-effort samples of local edit to canonical
application and the oldest pending edit while pending work exists. They
also count the first successful SSE fallback in an editor session and stale
retries actually sent after catch-up. Reports are batched about every five
seconds and may be dropped during disconnects, tab closure or heavy input.
Metrics labels contain no room, client or document identifiers.

## Backup and restore

Schedule backups according to your recovery objective. Store backups away
from the live volume. Test restoration into an isolated instance and verify
the document head, history export, settings version and readiness.

- **SQLite**. Use an online backup with the SQLite backup interface, for
  example `sqlite3 /data/potampad.db ".backup '/backup/potampad.db'"`.
  `VACUUM INTO` to a new file also takes a consistent snapshot. Restore the
  backup to a fresh data directory with correct ownership. Stop the target
  process before switching to the restored directory.
- **PostgreSQL**. Use `pg_dump -Fc -f potampad.dump` and
  `pg_restore --exit-on-error --no-owner --no-acl -d potampad_restore potampad.dump`.
  Use client tools matching the database major version. Supply credentials
  via the database client's protected configuration. Restore into an empty
  database, then point the test deployment at it.

After a restore, inspect `migrate status`, apply any required migrations and
check `/readyz`. Keep access to the restored database restricted because the
backup includes room content, history and access records.

## Test both databases

Set `POTAMPAD_TEST_POSTGRES_DSN` to a disposable database and run
`make check`. The same contract suite exercises SQLite and PostgreSQL. SQLite
runs in temporary directories. PostgreSQL contract tests write synthetic
rooms, so use a separate test database. CI configures its own PostgreSQL
service and requires the DSN. The restart and restore test creates and
removes two temporary databases, so provision the test role with `CREATEDB`.

## Participant context defaults and verification prerequisites

`context_tracking_enabled` may be set through TOML, environment, or the
administration settings page. A stored administrative override takes precedence;
resetting it inherits configuration. Changing it only affects newly created
rooms. Ordinary participants report page visibility and focus when enabled;
reviewers are excluded. Server-observed connection gaps shorter than two
seconds are filtered.

To require creation/export verification, configure `protection.pow.secret_file`
on the server first and restart the backend, then enable the appropriate
verification switch in administration. This secret is deployment-only and is
never returned or accepted by the settings API. A missing secret produces a
field-level validation error with recovery instructions. The patch is rejected
without partially changing other settings.
