# 0014: Classroom storage and runtime preparation policy

Status: accepted.

Classroom management extends existing rooms through optional relational records.
Migration 00014 adds tokens, groups, room extensions, admissions, content blobs,
file references, management audit and idempotent operation receipts. Ordinary
rooms acquire no extension row. UUID identifiers, microsecond UTC timestamps,
and 64-bit counters preserve the existing PostgreSQL/SQLite conventions.
Resource ownership uses foreign keys; deleted token IDs remain plain audit actor
identifiers. The operation principal/request pair and operation/room pair are
unique. Deadline, group membership, active admission and retention queries have
indexes. Execution and admission authorization remain separate concerns.

System termination needs no invented reviewer. Closed rooms may have a null
`closed_by`, while reviewer IDs keep their participant foreign key and closed
rooms still require their timestamp and final revision/event boundary. The final
boundary reader accepts null. Public system-close events and protocol version 3
will be implemented with their consuming management endpoints.

SQLite rebuilds the rooms table inside the migration transaction with deferred
foreign keys. Before replacing it, the migration preserves archival blocks,
archive progress, review note versions and context intervals in temporary tables:
`DROP TABLE` otherwise executes their cascading deletes even with deferred keys.
It restores these children, verifies all foreign keys, and clears the deferred
replacement counter before committing. Foreign-key enforcement stays enabled.
PostgreSQL replaces only the closure constraint.

Downgrade is permitted when classroom tables are empty and no system closure
exists. Otherwise a named constraint rejects downgrade before dropping tables;
restore the pre-upgrade backup together with its application version. Empty
schema rollback and re-upgrade are covered on both drivers.

Runtime preparation is captured in each new room's execution policy. The three
editable fields are `code_execution.preload_mode` (`lazy`, `parallel`,
`before_join`), `preload_timeout` (positive, at most 15 minutes), and
`preload_retries` (0 through 5). Defaults are lazy, 300 seconds, and 2 retries.
Browser projections express the timeout in milliseconds. Old snapshots without
the preparation fields project the same lazy defaults without rewriting stored
policies. Existing 60-second runtime-load limits remain unchanged.

The setting precedence is administrator override, explicit TOML, environment,
then default. Null removes an override. Administrator duration values use integer
milliseconds. Only the three preparation fields are editable; startup execution
limits are not. Resolving overrides copies execution policy before modification,
so new defaults cannot change existing snapshots or inherited configuration.
Routes and classroom capability are published with their implementations, not
with this storage foundation.

## Subsequent changes

For the implemented protocol 3 behavior, follow
[runtime and dataset identity](0017-immutable-runtime-and-datasets.md),
[durable operations](0018-durable-classroom-operations.md) and the
[classroom API](../../api/classroom.md).
