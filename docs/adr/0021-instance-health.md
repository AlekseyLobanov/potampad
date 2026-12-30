# Instance health

The HTTP process probe is independent of storage. Traffic readiness requires
a running lifecycle, a published runtime configuration and compatible storage.
The shared health service coalesces storage probes and caches both outcomes for
one second. Admin diagnostics add passive observations from actual job runs.
Metrics use the same service for periodic measurements.

Only fixed reasons are exposed. Verbose public readiness is opt-in. The admin
endpoint uses the existing in-memory administrator session. SQLite write mode
is unsupported and PostgreSQL readiness checks transaction mode without writing.
See [health operations](../health.md).
