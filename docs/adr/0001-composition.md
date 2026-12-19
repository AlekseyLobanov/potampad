# ADR-0001: preserve template composition

Accepted scaffold: Fx only at composition boundary, typed config, independently
filtered Zap outputs, explicit root logger cleanup after Fx, Cobra CLI, separate
SQL dialect migrations. Preserve exact .golangci.yml and 70% per-package coverage.
The private parent owns cross-repository tooling. Domain code must not depend on
its paths. New business dependencies require review.
