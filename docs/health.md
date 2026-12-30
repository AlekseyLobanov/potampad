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
transitions use a bounded log queue; a stalled log sink cannot delay draining.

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

Concurrent probes share the same storage check. Both successful and failed
results can be reused for one second after completion. A probe does not write test records. On SQLite, `database_writable` reports `skipped` with reason `unsupported`. A successful PostgreSQL mode check does not guarantee free disk space or write permissions on every table.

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

Check the last successful run and the application logs. A stale result indicates that two scheduled intervals plus the operation
time budget have elapsed without a completed update. Disabled jobs and jobs awaiting their first scheduled run can report `disabled` and `unknown` respectively. Counters reset on process restart. Each report describes one instance.

When metrics are enabled, compare `potampad_database_ready` with `potampad_ready`. The first reflects database reachability and schema compatibility. The second includes lifecycle and all required checks. Metrics reflect the latest completed storage observation, with current lifecycle
and runtime settings. Scraping metrics does not force a new database probe.

## Schema compatibility and upgrades

Apply migrations using a binary compatible with the target schema. Drain old
instances before deploying a schema containing migrations they do not recognize.
For rollback, review the supported migration downgrade and archive restore
procedure before starting the older binary. The readiness check only reads
migration history.

The periodic metrics readiness sample runs every 30 seconds. HTTP and admin
requests can refresh the shared observation sooner. The storage probe has a 1.5-second budget,
and HTTP waits for up to two seconds.
