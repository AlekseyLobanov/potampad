# User simulation and load testing

Run the simulator from the backend repository against a disposable PotamPad
deployment with public room creation enabled. Each room has one candidate and
two or three distinct reviewers. The candidate joins as a participant. The
first reviewer creates the room and exchanges the review capability with the
remaining reviewers.

| Scenario | Candidate | Reviewers |
| --- | --- | --- |
| `interview` | Starts from a short Python search example, types batched edits roughly every 900 ms during bursts, pauses to think | Follow the document, send presence and inspect history |
| `refactor` | Simplifies a counting function, edits roughly every 300 ms during bursts and occasionally pastes about 1.5 KiB | Inspect history and occasionally make competing edits |
| `review` | Adds cases for a name normalization function roughly every two seconds during bursts | Read history, export it during editing, and reconnect one reviewer after they miss a candidate edit |

`mix` assigns profiles round-robin. The seed controls jitter and generated
edits. Actual completion times and edit interleaving depend on the target.
When an actor falls behind, the simulator skips overdue actions and counts
them. The document is trimmed once it exceeds 48 KiB to keep longer runs
within the default document limit.

## Run

```sh
go run -mod=readonly ./scripts/simulate-users.go \
  -base-url http://localhost:8080 \
  -rooms 3 -reviewers 2 -scenario mix -seed 42 \
  -transport ws -duration 60s \
  -metrics-url http://localhost:8080/metrics \
  -output ws-sqlite-3.json
```

Use `-transport sse` for POST+SSE. Set `-base-url` to the exact origin in
`server.public_url`. The generator can run on a separate host
from the backend and database, including when both services run on a remote
Docker daemon.

The duration starts once rooms and streams are set up. For larger runs, room
admission pauses between groups to respect the server's per-address reviewer
exchange limits. Plan for about seven additional minutes to prepare 100 rooms
with three reviewers. Run consecutive profiles against fresh disposable
deployments or allow the previous admission window to expire. Reviewers start
at different points in their action intervals. Final verification and close
start after the active workload has drained and are staggered by 100 ms per
room. Closed rooms remain in the database until normal cleanup.

## Compare runs

Keep the simulator build, seed, room count, reviewer count, profile, duration,
transport, database settings, proxy path and resource limits fixed between
builds.
Record the build revisions and host configuration alongside each JSON report.
For a first pass, run 3 rooms for smoke coverage and 30 and 100 rooms as
separate load steps. Repeat each step on SQLite and PostgreSQL, separately for
WS and POST+SSE. Use a fixed scenario per run when comparing that scenario
in isolation. Use multiple repeats to estimate run-to-run variance.

The report includes p50/p95/p99/max and sample counts for bootstrap, canonical
echo, history, export and reconnect catch-up when exercised. Echo latency
runs from batch submission to application of the sender's canonical event.
It excludes browser rendering and time spent batching local keystrokes.
With `-max-echo-p95 1s`, the simulator exits nonzero if any profile's
candidate p95 exceeds one second. Treat this as a starting threshold for a
controlled LAN test. Also compare confirmed updates, missed actions, errors
and completed rooms. A faster p95 with fewer confirmed updates can indicate
a worse run.

The simulator checks edit receipts against canonical events and verifies each
participant's final text and revision against the server head. It validates
revision pages at the reviewer's journal cut, and checks export framing and
event sequence as it reads the response. Export latency includes transfer and
streaming validation. Transport, API and convergence failures produce a
nonzero exit and a report. The simulator closes each verified room. Export
replay and running the synthetic code are outside this check.

## CPU, RAM and database

Collect resource samples from the target during the same interval as
`ActiveStarted` through `ActiveFinished` in the report. `SchedulingEnds` marks
the end of planned action starts. `ActiveFinished` marks completion of those
actions, before final verification and close. Capture an idle baseline and
retain raw time series alongside the run.

- **CPU and RAM.** With the Docker CLI pointed at the test daemon, collect
  time-stamped container stats for the backend and the PostgreSQL container,
  when present. Record CPU percent, memory usage and limits, and block I/O.
  If Prometheus already scrapes container metrics, use CPU time deltas and
  memory working set from the existing scraper.
- **PotamPad and DB pool.** Pass `-metrics-url` to capture timestamped samples
  of PotamPad's connection counts, batch outcomes, server latency histograms,
  SQLite busy errors, pool usage and wait counters. Use counter deltas between
  samples tagged `before_workload` and `after_workload` for the active interval.
- **PostgreSQL.** Record database size before and after the run with
  `pg_database_size(current_database())`. Sample `pg_stat_database` and
  `pg_stat_activity` for transactions, block reads, temp bytes, deadlocks,
  connections and waits.
- **SQLite.** Measure the database and WAL files before and after the run.
  Attribute SQLite CPU and RAM to the backend container.

For example, run this alongside the simulator on a machine that has access to
the test Docker context. Supply the actual test container names and stop the
sampler after the run. Include only the backend container for SQLite.

```sh
while true; do
  date -u +%FT%TZ
  docker stats --no-stream --format '{{json .}}' backend postgres || break
  sleep 5
done > container-stats.log
```
