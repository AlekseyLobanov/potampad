# ADR 0004 · Room policy resolution

Each room starts with a versioned policy copied in its creation transaction.
The server resolves new-room defaults from built-in values, environment
variables, explicitly present TOML fields, and persisted administrator
overrides, in increasing order of priority. A null override restores the
lower-priority value. The settings view reports the source of each field.

Deployment settings stay outside the editable projection. Database and
administrator secrets choose between a direct value and a file at each
configuration source. Config validation rejects conflicting inputs and
prevents an administrator-only creation mode without an administrator token.

TOML and environment durations use Go duration strings. Administrative
override durations use integer milliseconds. Go policy snapshots carry
typed durations and a schema version. The UI contract defines its own
role-specific projection from the snapshot.
