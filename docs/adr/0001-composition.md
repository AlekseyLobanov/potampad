# ADR-0001: preserve template composition

Accepted scaffold: Fx only at composition boundary, typed config, independently
filtered Zap outputs, explicit root logger cleanup after Fx, Cobra CLI, separate
SQL dialect migrations. Preserve exact .golangci.yml and 70% per-package coverage.
The private parent owns cross-repository tooling. Domain code must not depend on
its paths. New business dependencies require review.

Cobra dispatches to separate Fx graphs for serving, migrating and validating
configuration. The server graph provides the configuration, database, logger,
repositories, application services, router and listener. Validation resolves
only configuration. Migration commands resolve configuration and storage and
run their operation synchronously after Fx starts. The database remains open
until the operation returns, including during cancellation. Server hooks start background workers
and drain requests and streams on shutdown. The command scope releases
provider resources in reverse order after Fx shuts down, including when
provider construction or startup fails.
