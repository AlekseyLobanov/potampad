# Instance health and readiness

Use `GET /healthz` to check whether the HTTP process responds. Use `GET /readyz` to decide whether to send traffic to this instance. Use the HTTP status code for automation. A dependency outage alone should not trigger a restart loop.

| Request | HTTP | Body |
|---|---|---|
| GET /healthz | 200 | `{"status":"ok"}` |
| GET /readyz | 200 | `{"status":"ready"}` |
| GET /readyz | 503 | `{"status":"unavailable"}` |

All diagnostic responses use `Cache-Control: no-store`. Public readiness evaluates
required checks only. Optional component observations use in-memory state,
including the export staging lifecycle, without waiting for artifact creation.

The log event `application readiness changed` records aggregate readiness,
the failed check keys and safe reason codes when they change. Database readiness
logs describe reachability and schema compatibility. A read-only PostgreSQL
instance can have database readiness 1 with application readiness 0. Readiness
transitions use separate bounded log queues for database and application state.
Each queue retains up to 16 waiting events and has at most one active writer,
which exits when its queue empties. A slow sink can delay or coalesce log
entries, while retaining the latest state. SQL connections are returned before
database log events are queued. A stalled transition sink cannot delay the
storage observation, cache update or drain. Logs may be lost at process exit.

A startup failure can prevent the HTTP listener from serving requests. Check application logs if the connection fails. During shutdown, readiness fails while the listener is still serving probes. After shutdown the connection closes.

## Find a failed check

Restrict access to the readiness route at the proxy before enabling verbose output. Anyone who can reach the route can request details when this option is enabled. The default is off. Set `POTAMPAD_SERVER_READINESS_VERBOSE=true` or add this entry to the existing server section.

```toml
[server]
readiness_verbose = true
```

An explicit TOML value takes precedence over the environment variable.
With verbose output enabled, use exactly one `verbose` parameter, with an empty
value, `1` or `true`. Invalid or repeated values return the short response.

Query the application port directly. Adjust the address for your installation. Keep the error body when troubleshooting HTTP 503.

```sh
curl -sS -i 'http://127.0.0.1:8080/healthz'
curl -sS -i 'http://127.0.0.1:8080/readyz?verbose'
```

For example, a PostgreSQL connection timed out. The application cannot determine whether migrations are current.

```json
{
  "status": "unavailable",
  "checks": {
    "lifecycle": {"status": "ok"},
    "database": {"status": "failed", "reason": "timeout", "duration_ms": 1500},
    "migrations": {"status": "skipped", "reason": "database_unavailable"},
    "database_writable": {"status": "skipped", "reason": "database_unavailable"},
    "runtime_settings": {"status": "ok"}
  }
}
```

| Reason | What to inspect |
|---|---|
| starting, draining | Check startup progress or shutdown events. Keep traffic off this instance. |
| database_unavailable, timeout | Check database availability, pool pressure, locks and connectivity from the application. |
| migrations_pending | Run `potampad migrate check` with the deployment configuration. Review the migration procedure before applying pending changes. |
| unknown_migrations | Compare the deployed binary with the schema. Restore a compatible binary or use a reviewed rollback plan. Do not edit the migration ledger. |
| migration_check_failed | Check database permissions and application logs for the migration inspection. |
| database_read_only, write_check_failed | Check the PostgreSQL target and transaction mode. |
| settings_unavailable | Check startup logs and runtime configuration validation. |

## Probe cost and timing

Each running application instance has one in-memory storage observation shared
by public readiness (short and verbose), admin health and the periodic metrics
sampler. Successful and negative results have the same one-second TTL measured
from completion. Concurrent requests after expiration wait for a single
in-flight measurement. Canceling one request only stops that request's wait.
The probe has a 1.5-second budget; HTTP waits for up to two seconds. An expired
success is not returned as a fresh HTTP result. Lifecycle and loaded runtime
settings are checked on each response.

A complete check against an accessible migrated schema uses three SQL
statements on SQLite (reachability, migration-table existence and migration
ledger) and four on PostgreSQL (the same three plus
`SHOW transaction_read_only`). Failures can terminate checks early; connection
establishment and driver protocol operations are separate. No test records or
healthcheck results are written to the application database. SQLite
`database_writable` reports `skipped` with reason `unsupported`. A successful
PostgreSQL mode check does not guarantee free disk space or write permissions
on every table.

While the database is unavailable, readiness returns 503 after the cached
result expires and the next measurement fails. Liveness stays available.
Existing administrator sessions can retrieve the failure report. With regular
requests, detection and recovery can take up to the remaining TTL plus the
time until the next request and its measurement budget. During quiet periods
the metrics sampler runs every 30 seconds if enabled; its latest completed
observation can therefore be older. Scrapes do not issue readiness SQL.

For external probes, a few seconds between readiness requests is generally
sufficient; choose the cadence and failure threshold for your deployment.
Frequent requests reuse the storage observation but still consume HTTP and
CPU resources. Restrict diagnostic routes to trusted monitoring/proxy
networks where possible, especially with verbose enabled. Admin diagnostics
require the existing authenticated session.

## Inspect background services

Sign in as an administrator and open the information panel. The panel reads `GET /api/v1/admin/health` using the existing session. It works with Prometheus disabled. The information panel refreshes health
independently of metrics and history requests. Health requests have a five-second
timeout; metrics and history requests each have a ten-second timeout. The last
health report is marked stale when its age exceeds the selected refresh interval
plus five seconds, including while automatic refresh is paused. HTTP 200 on this route means the report was delivered. Read the report for the instance state.

- **ok** means required checks passed and no optional issue has been observed.
- **degraded** means the instance can serve traffic while a secondary function needs attention.
- **unavailable** means at least one required condition failed.

For example, an archive job can fail while users continue editing. The following excerpt shows the affected entry.

```json
{
  "status": "degraded",
  "live": true,
  "ready": true,
  "checked_at": "2026-12-30T10:30:01Z",
  "checks": {
    "archive": {
      "status": "degraded",
      "reason": "last_run_failed",
      "checked_at": "2026-12-30T10:30:00Z",
      "last_success_at": "2026-12-30T10:15:00Z",
      "consecutive_failures": 3
    }
  }
}
```

The optional observations are outcomes of normal background work, held in memory:

| Check | Source |
|---|---|
| runtime_refresh | Runtime settings refresh, retaining the last accepted snapshot |
| room_deadlines | Room expiration sweep |
| history | History expiration sweep |
| retention | Retention cleanup, including nested operations |
| group_retention | Group retention sweep |
| archive | Archive sweep when configured |
| classroom_exports | Atomic staging lifecycle availability |

Check the last successful run and the application logs. A stale result indicates that two scheduled intervals plus the operation
time budget have elapsed without a completed update. Disabled jobs and jobs awaiting their first scheduled run can report `disabled` and `unknown` respectively. Counters and observations reset on process restart. Each report describes one instance.
When built-in metrics history is enabled, it uses a bounded in-memory circular
buffer; neither that history nor health observations are persisted in the
application database.

When metrics are enabled, compare `potampad_database_ready` with `potampad_ready`. The first reflects database reachability and schema compatibility. The second includes lifecycle and all required checks. Metrics reflect the latest completed storage observation, with current lifecycle
and runtime settings. Scraping metrics does not force a new database probe.

## Schema compatibility and upgrades

Apply migrations using a binary compatible with the target schema. Drain old
instances before deploying a schema containing migrations they do not recognize.
For rollback, review the supported migration downgrade and archive restore
procedure before starting the older binary. The readiness check only reads
migration history.
