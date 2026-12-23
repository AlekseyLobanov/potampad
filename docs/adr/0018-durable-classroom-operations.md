# Durable classroom actions and admission provenance

Classroom actions use the existing SQL store as their restart authority. An
accepted action fixes member IDs and metadata versions under the group lock.
Each item commits its room mutation, audit and outcome together. Historical
item room IDs deliberately have no live room FK, so member deletion remains a
reportable outcome. The operation FK still owns item cleanup. Downgrade refuses
state that the previous schema cannot represent instead of deleting history.

Accepted API jobs retain only the authenticated token ID and recheck current
permission before every item. The original HTTP request still authenticates its
bearer. Accepted administrator jobs use the existing global admin principal;
logout and token rotation do not cancel them, while disabled configured admin
authority stops remaining work. No worker credential or cookie is persisted.

An ordinary-room upgrade must distinguish real students, including lost or
logged-out sessions, from delegated review identities. `participants.role` alone
cannot do this: delegated review historically uses a participant row and a
session delegation flag. Migration017 records `participants.delegated_only`
from all historical delegated sessions, including expired and revoked ones.
Mixed delegated and nondelegated session history preserves student eligibility.
New delegated identities set this origin flag atomically with creation. Normal
student session creation never sets it; delegation always creates a fresh
identity. The origin survives session cleanup. Admission backfill excludes
these identities and preserves existing admissions, revocations and first start.
Downgrade refuses a delegated-only origin whose supporting session history has
already been removed, because dropping that flag would erase provenance.

The lifecycle worker scans pending job IDs in pages of128 and advances its cursor
past failures. Each job receives a32-item transaction budget per sweep, ensuring
other jobs get a turn. Healthy progress starts another sweep immediately; idle
or error sweeps wait250ms before retrying. Only the first error plus a count is
retained for rate-limited logging, so backlog and error volume do not create an
unbounded memory queue. Cancellation is checked between pages, jobs and items.
Every item still takes its own locks and resamples its deadline and authority;
fair scheduling never substitutes acceptance time for execution-time checks.
