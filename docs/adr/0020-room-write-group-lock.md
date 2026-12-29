# ADR 0020: shared PostgreSQL group fence for room writes

## Context

Room writes acquire the group lock before the room lock. Group membership is
immutable after room creation. A PostgreSQL `FOR UPDATE` group row lock
serializes writes to distinct rooms in the same group, including accepted
edits, although the room row already serializes room-local mutations.

A diagnostic with 50 independently editing rooms at 500 offered revisions
per second observed about 333 accepted revisions per second and accumulated
lock waits on the group row. Separate groups completed the offered rate. A
candidate with `FOR KEY SHARE` also completed the offered rate in one group.

## Decision

Use `FOR KEY SHARE` for the group fence acquired by room writes. The room
row continues to use `FOR UPDATE`. Group-level lifecycle, expiry, creation,
dataset mutations, review-link management, and group operation items
continue to acquire an explicit `FOR UPDATE` group row lock. That lock
conflicts with the room fence, so those operations cannot pass a live room
write. Every authority, expiry and room-state check remains in the same
transaction after the applicable lock.

Admission and closure can freeze group files by updating a non-key column.
`FOR KEY SHARE` permits PostgreSQL's non-key update lock, while `FOR SHARE`
would require a conflicting lock upgrade. The file mutation transaction
acquires the exclusive group lock before checking whether files are frozen.
A group freeze and a file mutation therefore still serialize. SQLite keeps
its existing transaction and writer locking behavior.

## Verification

The group fence tests exercise parallel room locks, a queued exclusive
management lock, a non-key update while that manager is queued, and
concurrent first joins and closures. Existing post-lock authority, deadline,
file mutation and group lifecycle tests remain applicable. The complete
PostgreSQL and SQLite race/contract gate and matched load comparisons are
required before adopting the candidate.
