# ADR 0019: group-scoped review and bounded analytics cache

Group review credentials consist of an independently revocable link and a
browser session. Both use hashed random secrets in the shared database. The
session cookie is scoped to the link path. Group membership and authority are
checked inside each transaction. The new routes do not issue a room role or
participant session. Administrators use the same overview and room history
projections through a separate authenticated prefix.

The overview batch-reads accepted student edit totals (including additions
and removals), runs, and context intervals. The exact history reuses the
existing cut resolver, replay, and timeline calculation. Separate cache keys
allow overview facts to lag by up to five seconds while exact history is
keyed by event cut, window, point limit and policy. Metadata, authority and
room membership are loaded from the database every time. Each process owns a
shared bounded LRU for serialized numerical results, with a conservative
entry overhead and an admission limit for large entries. Followers release
their database transaction before waiting on a calculation, then authorize
and resolve their cut again. Cache contents can never grant access to data.

The initial NAS diagnostic on a 240 KiB room with 20,000 revisions and 80
points found 64.82 ms/op without caching versus 13.36 ms/op for five calls
including the cold call (four hits). It retained approximately 17 KiB per
result. Full load and active-edit validation are tracked by the integration
acceptance protocol. No persistence of derived aggregates or synchronous
analytics recomputation on writes is introduced.

The subsequent NAS advancing-cut experiment measured a median of 62.76 ms
per request with the result cache enabled (all misses), compared with 63.35 ms
when disabled. A temporary benchmark reused the current UTF-16 width vector
and a prefix of 20,000 facts. Recalculation with each additional 40-revision
batch matched the full JSON result on all measured cuts and reduced average
cost to 5.35 ms for the 240 KiB case. Its minimum retained memory was
3,285,760 bytes per room, excluding referenced strings and allocator overhead.
That exceeds the 1/8 entry admission limit and would leave room for only a few
active histories in the shared 10 MB budget. The first release retains
completed analytics results and numeric group snapshots; incremental exact
history continuation remains an optimization candidate requiring a compact
fact representation and eviction-aware state. The advancing-cut cache path
itself did not show a measurable regression in this diagnostic.

In a synchronized five-reviewer diagnostic, claiming the group calculation
only after retrieving room metadata scanned fewer rows but did not reduce
aggregate SQL time. The follow-up claims a cold group/window calculation
immediately after the shared-database authority check. Followers close their
read transaction, wait, and reauthorize before fetching fresh room metadata.
A freshly calculated membership fingerprint includes room IDs, first entry,
closure, and context recording policy. It gates cache use and invalidation;
a snapshot never supplies facts newer than its own event and review cuts.

A two-process PostgreSQL diagnostic with fifty independently writing rooms
and five alternating reviewers measured 2.617 seconds aggregate overview SQL
time without caching and 1.109 seconds with caching (57.6% lower), while all
3,000 accepted edits and final exact history results matched in each profile.
The enabled-cache overview p95 was 58.90 ms and confirmation p95 was 14.66 ms,
compared with 14.08 ms without observers. These short measurements support
the bounded group-result policy; longer repeated profiles are recorded by
the integration benchmark protocol.
