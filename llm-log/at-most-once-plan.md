---
name: Option B At-Most-Once
overview: Go + SQLite scheduler with an at-most-once dispatch guarantee. Each due occurrence is claimed durably in the same transaction that creates its run row, before the command is started; a claimed run is never dispatched again, and a run cut off by a crash becomes a terminal, visible `interrupted` row. One-second poll, no `pending` state.
todos:
  - id: b-skeleton
    content: Go module, HTTP server with /healthz and graceful stop, testify, harness that runs the real binary, Dockerfile, compose (service, test, lint), golangci-lint, CI with lint, test and compose-up jobs
    status: completed
  - id: b-store
    content: "SQLite store: modernc.org/sqlite, WAL, synchronous=FULL, one write connection, migrations for schedules and runs, database file in /data"
    status: completed
  - id: b-api-schedules
    content: "Schedules API: create, list, read, delete (soft), pause, resume; validation of cron or interval, timezone, command; next due time in the schedule's timezone"
    status: completed
  - id: b-dispatch
    content: "Tick loop every 1s: one transaction per due schedule inserts the run as running, missed or skipped and advances next_due_at"
    status: completed
  - id: b-exec
    content: "Executor: sh -c with env and workdir, own process group, max runtime, start failure and timeout recorded as failed with a reason, exit code and duration saved"
    status: completed
  - id: b-recover
    content: "Boot recovery before the tick loop and HTTP start: every running row becomes interrupted, with a reason and a warning log line"
    status: completed
  - id: b-killtest
    content: Kill test (SIGKILL mid-run, restart inside the grace period) and crash-before-launch test (failpoint after the claim commit)
    status: completed
  - id: b-history
    content: Run history per schedule, newest first, cursor pagination, nullable fields and reason exposed
    status: completed
  - id: b-export
    content: Export and import schedules as JSON, import is an upsert by id
    status: completed
  - id: b-shutdown
    content: Drain in-flight runs on SIGTERM, stop_grace_period in compose, publish the port on 127.0.0.1 only
    status: completed
  - id: b-docs
    content: README (API, What I did not finish, time spent) and DESIGN.md (guarantee, decisions, dropped designs, assumptions) written to match the code; public GitHub repo and first CI run
    status: in_progress
isProject: false
---

# At-most-once scheduler (Go + SQLite)

Decided by Tom on 11 Dec 2026, after a second-opinion review: at-most-once, one-second poll, no `pending` state.

## Guarantee (the text for DESIGN.md)

For each due occurrence, the scheduler durably claims it before starting the command and makes **at most one dispatch attempt**. A claimed occurrence is never dispatched again automatically. If the service dies after the claim, the run is recorded as `interrupted`: its outcome is unknown. An occurrence that is not claimed within the grace period is recorded as `missed`.

What this does not promise:

- that an occurrence runs (a crash between the claim and the launch means it never does)
- that the command's side effects happen once (the command may be cut off part-way)
- anything about processes the command starts itself

Why: commands are arbitrary shell, so the scheduler cannot assume one is safe to repeat.

## Stack

- Go 1.26, stdlib `net/http`, `log/slog`, testify for assertions
- SQLite via `modernc.org/sqlite` (pure Go), WAL mode, `synchronous=FULL`, one write connection, file in `/data` on a named volume
- `github.com/robfig/cron/v3` as a parser only (`Schedule.Next(t)`), not its in-memory runner
- `import _ "time/tzdata"`; the next due time is computed in the schedule's own timezone, never the machine's

## Data model

- `schedules`: id, name, kind (cron or interval), expr, timezone, command, env JSON, workdir, paused, `next_due_at`, created_at, deleted_at
- `runs`: id, schedule_id, due_at, status, reason, command, claimed_at, started_at, finished_at, duration_ms, exit_code, last_due_at, occurrence_count
- One row per occurrence, with one exception: a `missed` row can stand for a range of consecutive occurrences, from `due_at` to `last_due_at`, with `occurrence_count` saying how many. For every other row `last_due_at` is null and the count is 1
- `UNIQUE(schedule_id, due_at)`: an occurrence can never be created twice
- Statuses: `running`, `succeeded`, `failed`, `interrupted`, `missed`, `skipped`
- `claimed_at` is the claim commit. `started_at` is written after the command has actually been launched, and is the "when it started" the brief asks for. `duration_ms` is measured from the launch
- An `interrupted` run with `started_at` set definitely started. With `started_at` null it may never have started, or the service died before it could record the launch
- `started_at`, `finished_at`, `duration_ms` and `exit_code` are null whenever they are unknown (`interrupted`, `missed`, `skipped`, start failure); `reason` says why
- `runs.command` is a copy of the command that was dispatched, so history stays true if the schedule is later changed by import
- All times stored in UTC

## The three code paths that carry the guarantee

1. **Dispatch (tick loop, every 1s, one goroutine)**: for each schedule that is not paused, not deleted and has `next_due_at <= now`, ONE transaction inserts the run row and advances `next_due_at`. The row is inserted as:
   - `missed`, if the occurrence is older than the grace period
   - `skipped`, if a run of the same schedule is still `running` (checked in the same transaction)
   - `running`, otherwise. This row is the claim
2. **Execute (one goroutine per claimed run)**: only after the dispatch transaction has committed, and only if that transaction itself inserted the row as `running` (one row affected). A row that already existed is never executed; the unique constraint stops a duplicate row, this check stops a duplicate launch. After a successful launch, write `started_at`. When the command ends, write `succeeded` (exit 0) or `failed` with exit code and duration.
3. **Recover (at boot, before the tick loop and the HTTP server start)**: every `running` row becomes `interrupted`. Nothing is re-queued.

```mermaid
stateDiagram-v2
    [*] --> running: dispatch tx inserts the claim and advances next_due_at
    [*] --> missed: occurrence older than the grace period
    [*] --> skipped: previous run of the schedule still running
    running --> succeeded: exit 0
    running --> failed: non-zero exit, timeout or could not start
    running --> interrupted: found running at boot
```

Crash windows, and what the history shows after restart:

- **Before the dispatch transaction commits**: nothing was written. The occurrence is dispatched if still inside the grace period, otherwise `missed`.
- **After the claim, before the launch**: `interrupted`, `started_at` null. The command never ran and is not retried. This is the zero-run window.
- **After the launch, before `started_at` is saved**: `interrupted`, `started_at` null, although the command did start.
- **During the command**: `interrupted`, `started_at` set. The command was cut off or orphaned.
- **After the command exits, before the result is saved**: `interrupted`, `started_at` set, although the work completed.

## API

- `POST /schedules`, `GET /schedules`, `GET /schedules/{id}`, `DELETE /schedules/{id}`
- `POST /schedules/{id}/pause`, `POST /schedules/{id}/resume`
- `GET /schedules/{id}/runs?limit=&cursor=`: newest first, cursor pagination
- `GET /schedules/export`, `POST /schedules/import`: JSON array of schedules
- `GET /healthz` (already built; the harness, compose healthcheck and CI use it)
- An invalid cron expression, interval or timezone is rejected with 400 at create and import

## Decisions (all go into DESIGN.md)

- **Finding due jobs**: poll every second. A job can start up to about a second late; the row shows both due time and claim time. Sleep-until-next-due with a wake-up signal is noted as the next step.
- **Grace period**: an occurrence may be dispatched up to 60s late (configurable). Kubernetes calls this `startingDeadlineSeconds`, APScheduler `misfire_grace_time`.
- **Several occurrences due at once** (after downtime): only the latest is a candidate for dispatch. The earlier ones are recorded as one `missed` range row with structured fields: first due time, last due time and count. Nothing is dropped silently, and a long outage cannot flood the table.
- **Overlap**: if the previous run of a schedule is still `running`, the new occurrence is `skipped` with a reason. Later occurrences keep being skipped until it ends. This holds while the service is alive; see Orphans under Assumptions for the case where it does not.
- **Timezone**: the schedule's zone is baked into the parsed cron schedule (`CRON_TZ=<zone>` prefix), so the result cannot depend on the zone of the clock value passed in. An expression that carries its own `TZ=` or `CRON_TZ=` prefix is rejected. Checked on 12 Dec 2026 with robfig/cron v3.0.1: with no zone given, the library silently uses the zone of the time passed to it.
- **Daylight saving time** (decided by Tom, 12 Dec 2026): the library's behaviour is adopted as the policy, pinned to robfig/cron v3.0.1 and by a test. A local time that does not exist is skipped that day (`30 2 * * *` in New York does not run on 8 Mar 2026). A local time that happens twice runs twice (`30 1 * * *` runs at 01:30 EDT and again at 01:30 EST on 1 Nov 2026). Those are two occurrences an hour apart, each dispatched at most once.
- **Interval schedules**: next due time is the previous due time plus the interval, not the finish time. Minimum interval 1s.
- **Commands**: `sh -c`, with the schedule's env and working directory plus `SCHEDULER_RUN_ID`, in their own process group, max runtime 1h. On timeout the whole group is killed and the run is `failed` with reason `timeout`.
- **Could not start** (for example a bad working directory): `failed` with the error as reason and no exit code.
- **Shutdown**: SIGTERM stops the tick loop and waits up to 30s for in-flight runs, so a normal deploy does not interrupt work. Anything still running is killed by process group; it ends as `failed` if the service gets to record it, otherwise `interrupted` at next boot. Compose sets `stop_grace_period` above 30s.
- **Pause**: a paused schedule is not dispatched; an in-flight run finishes. Occurrences during a pause are not recorded, because the pause is deliberate.
- **Resume**: sets `next_due_at` to the next due time after now. No backfill.
- **Delete**: soft, so history stays readable. A deleted schedule is not dispatched; an in-flight run finishes.
- **Import**: upsert by id. It replaces the definition and the paused flag, restores a deleted schedule, and never touches existing runs. `next_due_at` is kept when nothing about the timing changed. It is recomputed from now only when the schedule is new, its kind, expression or timezone changed, or it goes from paused or deleted to active. So importing the same file twice changes nothing.
- **No retries**: none, including after a non-zero exit. A retry would be a second dispatch of the same occurrence.
- **No update endpoint**: not in the brief. Change a schedule by import, or delete and create.

## Assumptions (for DESIGN.md)

- **Durability**: the database survives the loss of the process or the container, as long as the volume is intact. It does not survive the loss of the host disk.
- **Trust**: no auth, and the API runs shell commands by design. The port is published on `127.0.0.1` only.
- **Orphans**: in Docker, when the service dies the container stops and its commands die with it. Outside a container (as in the kill test) a command can outlive the service and finish on its own; the run still shows `interrupted`. In that case the next occurrence of the same schedule can start while the orphan is still running, so the overlap rule is not guaranteed after a kill of the service process alone. Not tested at container level.
- **Clock**: the system clock is assumed to be roughly correct and not to jump.

## Not built (for "What I did not finish")

Command output capture, retries, `/metrics`, chaos mode, manual re-run of an interrupted run, status filter on history, a limit on concurrent commands, sleep-until-next-due.

## Dropped designs (for DESIGN.md)

- **At-least-once re-run after a crash**: the scheduler cannot know an arbitrary command is safe to repeat.
- **Postgres queue with leases and heartbeats**: over-engineering for one instance, where one boot-time sweep is exact and a lease is a timeout guess.
- **In-memory cron timers with the database only for definitions**: a restart loses fires with no record of what was missed.
- **A `pending` state before the claim**: it opened a window that needed its own rules for pause, delete, lateness and overlap. Claiming in the insert removes the window. It would come back with a limit on concurrent commands.

## Layout

- `cmd/scheduler/main.go`: wiring, signal handling
- `internal/store/`: SQLite, migrations, the dispatch and recovery transactions
- `internal/scheduler/`: tick loop, next-due calculation, recovery
- `internal/executor/`: `os/exec`, process group, timeout
- `internal/api/`: HTTP handlers
- `test/`: harness (built), kill test, crash-before-launch test

## Tests

One command: `docker compose run --rm --build test`. Lint: `docker compose run --rm lint`.

- **Kill test** (the real binary as a subprocess, temp database)
  - The command appends `start <run_id>` to a file, sleeps a few seconds, appends `end <run_id>`
  - Wait for `start`, SIGKILL the service, restart it well inside the 60s grace period
  - Wait until a later occurrence of the same schedule has `succeeded`, so the service has had every chance to dispatch again
  - Assert: one `start` line for the killed run id; that run is `interrupted` with `started_at` set; no run is left `running`
  - `end` lines are ignored, because the orphaned command may finish on its own
- **Crash-before-launch test**: `SCHEDULER_FAILPOINT=crash-after-claim` makes the service exit hard right after the dispatch commit. Assert after restart: no `start` line for that run id, the run is `interrupted` with `started_at` null, and it is never dispatched.
- **Unit tests**: recovery turns `running` into `interrupted`; dispatching the same occurrence twice creates one row and reports "not inserted" the second time; late occurrences become one `missed` range with the right count; overlap becomes `skipped`; importing the same file twice leaves `next_due_at` unchanged; next due time in a non-UTC timezone; the two DST cases above
- What the tests do not prove: "never, in any interleaving". That rests on the unique constraint and on the single dispatch goroutine, which the code and DESIGN.md have to make plain.

## Order of work

One small commit per part, lint and tests green before each commit. If time gets tight, the guarantee, the two crash tests, export and import, and honest docs come before anything else; the lint and compose-up CI jobs are extras the brief does not require.

1. Store and migrations
2. Schedules API
3. Dispatch transaction and tick loop
4. Executor
5. Boot recovery
6. Kill test and crash-before-launch test
7. Run history
8. Export and import
9. Shutdown drain and compose settings
10. README and DESIGN.md, then publish and check the first CI run
