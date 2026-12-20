# ADR 0003 · Room creation on SQLite and PostgreSQL

Room creation commits its alias reservation, immutable policy, reviewer grant,
creator and session, document head, snapshot zero and first event in one
transaction. An independent alias reservation survives eventual administrative
purge. Uniqueness conflicts are decided by the reservation insert, including
concurrent attempts to create the same alias.

SQLite uses WAL, foreign keys on each connection, a bounded pool and immediate
write transactions. PostgreSQL uses read-committed write transactions and locks
the existing room row for subsequent mutations. The SQL contracts run against
both drivers using temporary storage.

The original request base is distinct from the canonical base of an accepted
batch. The migration backfills legacy original bases and grants. The built-in
alias generator uses the short EFF list with provenance in the embedded resource
manifest. Aliases identify rooms. Reviewer access requires a separate secret.
