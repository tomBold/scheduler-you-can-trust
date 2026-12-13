# Design

Written for whoever picks this up next. It describes what the code does today.

## Guarantee

**At-most-once.** For each due occurrence of a schedule, the service saves a claim to disk before it starts the command, and it starts the command at most one time. A claimed occurrence is never started again: not after a crash, not after a failure, not by a retry.

What this costs:

- An occurrence may not run at all. If the service dies after the claim and before the launch, the command never starts and is not retried.
- A command may be cut off part-way, with its side effects half done.
- An occurrence that could not be started within the grace period is not started late.

None of these is silent. Each leaves a row in the run history (`interrupted` or `missed`) with a reason, and a warning in the service log: for an interrupted run at the next start, for missed occurrences when they are recorded. Running it again is a decision for a person.

Why not at-least-once: the commands are arbitrary shell. The service cannot know whether running one twice is safe (sending an email, charging a card), so it does not make that choice on its own. Exactly-once is not on offer: starting a process and committing a database row cannot be made one atomic step, so there is always a moment where a crash leaves one done and the other not.

The guarantee is about the service starting a command. It says nothing about what the command does, or about processes the command starts and leaves behind.

## The parts

One process and one SQLite file. The HTTP API only reads and writes rows; it never starts a command. The scheduler is the only part that claims a run and starts a command.

```mermaid
flowchart LR
    caller(["Caller"])

    subgraph service ["Scheduler service: one process"]
        subgraph api ["HTTP API: reads and writes rows, never starts a command"]
            schedulesApi["Schedules<br/>POST /schedules<br/>GET /schedules<br/>GET /schedules/{id}<br/>DELETE /schedules/{id}<br/>POST /schedules/{id}/pause<br/>POST /schedules/{id}/resume"]
            runsApi["Run history<br/>GET /schedules/{id}/runs"]
            transferApi["Export and import<br/>GET /schedules/export<br/>POST /schedules/import"]
            metricsApi["Metrics<br/>GET /metrics"]
        end
        tickLoop["Scheduler<br/>recovery at start,<br/>then a tick every second,<br/>trims old history hourly"]
        executor["Executor<br/>runs one command<br/>per claimed run"]
    end

    db[("SQLite file<br/>schedules, runs")]
    command(["sh -c command"])

    caller --> schedulesApi
    caller --> runsApi
    caller --> transferApi
    caller --> metricsApi
    schedulesApi -- "create, read, pause,<br/>resume, soft delete" --> db
    runsApi -- "read runs" --> db
    transferApi -- "read all, upsert by id" --> db
    metricsApi -- "count runs and schedules" --> db
    tickLoop -- "claim, start time, result" --> db
    tickLoop -- "claimed run" --> executor
    executor -- "start, wait, kill" --> command
```

### Database

The database has two tables. A schedule has many runs; a run is one due occurrence of its schedule (or, for `missed` and `skipped`, several of them in a row).

```mermaid
erDiagram
    schedules ||--o{ runs : "has"

    schedules {
        TEXT id PK
        TEXT name
        TEXT cron_spec "empty for an interval schedule"
        TEXT interval_spec "empty for a cron schedule"
        TEXT timezone "IANA name"
        TEXT command
        TEXT env "JSON object"
        TEXT workdir
        INTEGER paused "0 or 1"
        INTEGER next_due_at "moved forward by every dispatch"
        INTEGER created_at
        INTEGER deleted_at "null until deleted"
    }

    runs {
        INTEGER id PK
        TEXT schedule_id FK
        INTEGER due_at "first or only due time"
        INTEGER last_due_at "missed or skipped range only, else null"
        INTEGER occurrence_count "1, or more for a missed or skipped range"
        TEXT status "running, succeeded, failed, interrupted, missed, skipped"
        TEXT reason
        TEXT command "copy of what was dispatched"
        INTEGER claimed_at "null if never claimed"
        INTEGER started_at "null if no launch was recorded"
        INTEGER finished_at "null if unknown"
        INTEGER duration_ms "null if unknown"
        INTEGER exit_code "null if unknown"
        TEXT output "end of what the command printed, empty until it finishes"
        INTEGER output_truncated "1 if the beginning was dropped"
    }
```

Every time column is UTC in milliseconds. Two constraints on `runs` are not visible in the drawing, and both carry weight:

- `UNIQUE (schedule_id, due_at)`: an occurrence can have only one row.
- A unique index on `schedule_id` for rows with status `running`: a schedule can have only one run in progress.

## How the code keeps the guarantee

Three places, and the order between them is the whole point.

1. **Claim**: `Store.Dispatch` in `internal/store/runs.go`. One transaction per due schedule inserts the run row with status `running` and moves the schedule's `next_due_at` forward. Both happen or neither does. `UNIQUE (schedule_id, due_at)` means an occurrence can only ever have one row. The insert is `ON CONFLICT DO NOTHING`, and a claim is returned only if this transaction inserted the row.
2. **Launch**: `Scheduler.dispatchDue` and `Scheduler.execute` in `internal/scheduler/scheduler.go`. A command is started only from a claim that a committed transaction returned. SQLite runs with `synchronous=FULL`, so the commit is on disk before the launch. One goroutine does all the dispatching, so two dispatches never race.
3. **Recovery**: `Scheduler.RecoverInterruptedRuns`, called from `cmd/scheduler/main.go` before the tick loop and the HTTP server start. Any row still `running` belonged to the previous process, so it becomes `interrupted`. Nothing is put back in a queue. `next_due_at` was already moved in step 1, so the tick loop cannot pick the occurrence up again.

### Flow

The flow of one due occurrence, from the tick to its final status:

```mermaid
flowchart TD
    boot["Service starts:<br/>every run still running becomes interrupted"]
    tick["Tick, once a second:<br/>find schedules that are due,<br/>not paused and not deleted"]
    boot --> tick
    tick --> late

    subgraph claimTx ["1. Claim: one transaction per due schedule"]
        late{"Latest due occurrence<br/>later than the grace period?"}
        overlap{"Previous run of this schedule<br/>still running?"}
        missed["Insert run: missed"]
        skipped["Insert run: skipped, or add to the skipped row before it"]
        claim["Insert run: running<br/>This row is the claim"]
        commit["Move next_due_at forward<br/>Commit, synced to disk"]
        late -- yes --> missed
        late -- no --> overlap
        overlap -- yes --> skipped
        overlap -- no --> claim
        missed --> commit
        skipped --> commit
        claim --> commit
    end

    commit --> inserted{"Did this transaction<br/>insert a running row?"}
    inserted -- no --> nothing["No command is started"]
    inserted -- yes --> launch

    subgraph afterClaim ["2. Launch: only after the claim is on disk"]
        launch["Start the command with sh -c"]
        started{"Did it start?"}
        saveStart["Save started_at"]
        wait["Wait for the command to end"]
        launch --> started
        started -- yes --> saveStart
        saveStart --> wait
    end

    started -- no --> failedStart["failed: could not start"]
    wait -- "exit code 0" --> succeeded["succeeded"]
    wait -- "non-zero exit, or killed at<br/>max runtime or shutdown" --> failed["failed"]
    afterClaim -. "service dies anywhere in here" .-> interrupted["3. Recovery at the next start:<br/>interrupted, never started again"]
```

Not drawn: when several occurrences of a schedule are due at once, the ones before the latest are saved in the same transaction as one `missed` row.

### States of a run

A run row is written once as `running`, `missed` or `skipped`. Only `running` ever changes, and it changes once. No status leads back to `running`, which is the guarantee in one picture.

```mermaid
stateDiagram-v2
    [*] --> running: claim saved before the launch
    [*] --> missed: found too late, or a later occurrence was already due
    [*] --> skipped: previous run of the schedule still running

    running --> succeeded: exit code 0
    running --> failed: other exit code, could not start, killed at max runtime or at shutdown
    running --> interrupted: service stopped, set by recovery at the next start

    succeeded --> [*]
    failed --> [*]
    interrupted --> [*]
    missed --> [*]
    skipped --> [*]
```

The database enforces the one-way step: `FinishRun` and `MarkStarted` update a row only `WHERE status = 'running'`. A `skipped` row keeps its status but its count can grow while the same run is still in progress. Rows in a final status are removed by the history retention; a `running` row never is.

### States of a schedule

Only an active schedule is dispatched. Pausing or deleting a schedule does not stop a run that is in progress.

```mermaid
stateDiagram-v2
    [*] --> active: create, or import of a new id
    [*] --> paused: create or import with paused true

    active --> paused: pause, or import with paused true
    paused --> active: resume, or import with paused false
    active --> deleted: delete
    paused --> deleted: delete
    deleted --> active: import of the same id
    deleted --> paused: import of the same id with paused true
```

Going back to active (by resume, or by an import that un-pauses or restores) sets the next due time from now, so nothing from the time in between is caught up. A deleted schedule keeps its row and its run history.

### After a crash

What the history shows after a crash, by the moment of the crash:

- **Before the claim commits**: nothing was written. After the restart the occurrence is started if it is still inside the grace period, otherwise it is `missed`.
- **After the claim, before the launch**: `interrupted`, `started_at` null. The command never ran.
- **After the launch, before `started_at` is saved**: `interrupted`, `started_at` null, although the command did start. This is why the reason for a null `started_at` says the command "may never have started".
- **While the command runs**: `interrupted`, `started_at` set.
- **After the command ends, before the result is saved**: `interrupted`, `started_at` set, although the work was completed.

In none of these is a command started twice.

### What the tests prove, and what they do not

- **Kill test** (`test/kill_test.go`): starts the real binary, waits until a command has written `start <run id>` to a file, sends SIGKILL to the service, restarts it on the same database, and waits until a later occurrence has succeeded. Then it checks: the killed run is `interrupted` with its `started_at`; its run id has exactly one `start` line; no run id has more than one; every `start` belongs to a run with a saved claim; no due time has two rows.
- **Crash-before-launch test** (same file): `SCHEDULER_FAILPOINT=crash-after-claim` makes the service exit right after the claim commits. After the restart the run is `interrupted` with `started_at` null and its run id has no `start` line.
- Both tests were checked against a planted bug: with a change that re-runs interrupted runs at start-up, both fail. That change is not in the repository.
- **Crash-after-launch test** (same file): `SCHEDULER_FAILPOINT=crash-after-launch` makes the service exit right after the command is launched, before `started_at` is saved. After the restart the run is `interrupted` with `started_at` null, and its run id has exactly one `start` line: the command ran and was not started again.
- **Crash-before-result test** (same file): `SCHEDULER_FAILPOINT=crash-before-result` makes the service exit after the command has ended, before the result is saved. After the restart the run is `interrupted` with its `started_at` and no result, its run id has an `end` line and exactly one `start` line: the work was completed and was not started again.
- Store and planner unit tests cover the single pieces: the same occurrence is never claimed twice, a failed dispatch does not move the schedule, recovery is terminal.
- **Chaos test** (`test/chaos_unix_test.go`): three schedules due every second, with commands that sleep and fail at random, while the service is killed or stopped at random moments and left down for up to 3 seconds. Afterwards it checks that no run was started twice, that every due time from the first to the last has exactly one row, that every saved exit code is the one the command exited with, and that nothing is left `running`. The grace period is 2 seconds in this test, so both kinds of `missed` happen.
- The chaos test has not found a bug so far. Besides the 5 restarts of every test run, it was run by hand three times with 40 restarts each: about 1,000 rows, with every final status among them, and no check failed. It was also checked against a planted bug: with the `missed` row for superseded occurrences left out, it fails on the first gap. That change is not in the repository.

Not proven: that no interleaving at all can break it. That rests on the unique constraint, the single dispatch goroutine and the ordering above, which is why they are spelled out here. Power loss is not tested. Killing the whole container was tried by hand only.

## Decisions

- **Storage: SQLite in one file**, through `modernc.org/sqlite` (pure Go, no C compiler in the build). WAL mode, `synchronous=FULL`, one connection. The brief says one instance, and one file on a volume is the least that survives a restart. All times are stored in UTC as milliseconds.
- **Finding due jobs: poll once a second.** A run starts up to about a second after its due time; the row shows both `due_at` and `claimed_at`. Each poll is one query over the schedules table. Sleeping until the next due time is the next step if a second is too coarse.
- **Grace period (60s by default).** An occurrence found later than this is `missed`, not started. A job meant for 02:00 should not fire at 09:00 because the service was down overnight.
- **Several occurrences due at once** (after downtime): only the latest one can be started. The earlier ones become one `missed` row that holds the first due time, the last due time and the count. Nothing disappears, and a long outage cannot fill the table. One row covers at most 10,000 occurrences; a longer backlog becomes several rows, one per tick, and no command is started until the backlog is worked off.
- **Overlap: skip.** If the previous run of a schedule is still `running`, the new occurrence is saved as `skipped`. The check is in the claim transaction, and a partial unique index allows only one `running` row per schedule. Occurrences skipped one after another share one row that holds the first due time, the last due time and the count, so a long command cannot fill the table. Each skipped occurrence still logs its own warning. A pause does not start a new row: if a schedule is paused and resumed while its command is still running, the skipped row continues, and its range then also spans the pause. The count is still the number of occurrences that were skipped.
- **Timezone.** A cron expression is evaluated in the schedule's own timezone, never the machine's. The zone is put into the parsed expression (`CRON_TZ=`), because without it the cron library silently uses the zone of the clock value it is given. An expression that carries its own `TZ=` prefix is rejected. Timezone data is compiled into the binary.
- **Daylight saving time.** The behaviour of `robfig/cron` v3.0.1 is the policy, fixed by a test. A local time that does not exist is skipped that day (`30 2 * * *` in New York does not run on 8 March 2026). A local time that happens twice runs twice (`30 1 * * *` runs at 01:30 EDT and again at 01:30 EST on 1 November 2026). Those are two occurrences an hour apart, and each is started at most once.
- **Interval schedules.** The next due time is the previous due time plus the interval, not the finish time. The first run is one interval after the schedule is created. Minimum 1s.
- **Commands** run with `sh -c`, in the schedule's working directory, with the service's environment plus the schedule's `env` plus `SCHEDULER_RUN_ID`. Each runs in its own process group.
- **Command output** is kept so that a failed run can be investigated from the API alone. Standard output and standard error go into one buffer in memory, and it is saved in the same database write as the result, as the `output` field of the run. Only the last 16 KiB are kept, because the end is where a failing command usually says why, and a limit keeps one noisy job from filling the database; `output_truncated` says when the beginning was dropped. It is trimmed with the run by the history retention. Saving it only at the end is the simple choice and has a price: an `interrupted` run has no output.
- **Max runtime (1h by default).** After that the whole process group is killed and the run is `failed` with reason `timeout`.
- **Could not start** (for example the working directory does not exist): `failed` with the error as the reason, no exit code, no start time.
- **Shutdown.** SIGTERM stops dispatching and waits up to 30s for running commands, so a normal deploy interrupts nothing. Anything still running after that is killed and saved as `failed` with a reason. Compose gives the container 45s to stop.
- **Pause.** A paused schedule is not dispatched. A run in progress finishes. Occurrences during the pause are not recorded, because the pause was asked for.
- **Resume** starts from the next due time after now. Nothing is caught up.
- **Delete** is soft, so the run history stays readable. A run in progress finishes.
- **Import** is an upsert by id and never deletes. It keeps `next_due_at` unless the schedule is new, its cron, interval or timezone changed, or it goes from paused or deleted to active; then it is computed from now. So importing the same JSON twice changes nothing.
- **Run rows keep a copy of the command**, so history stays true after an import changes the schedule.
- **History retention (30 days by default).** Finished runs whose due time is older than this are deleted, at start-up and then once an hour, so the table does not grow without end. A run that is still `running` is never deleted. Schedules are not touched.
- **Metrics are counted from the database on every request**, not kept as counters in memory. `/metrics` reports occurrences per run status and schedules per state, in the Prometheus text format, written by hand without a client library. Counting from the database means a restart does not reset the numbers and they always agree with the run history. The price is that they cover only the history that is kept, so they can go down.
- **No retries**, also not after a non-zero exit. A retry is a second start of the same occurrence.

## Designs I dropped

- **At-least-once: re-run after a crash anything that was `running`.** It never loses a run, but it runs some twice, and for an arbitrary shell command the service cannot tell whether that is harmless. It only works if every job is written to be safe to repeat, which the brief does not say.
- **Postgres as a queue, with leases and heartbeats.** This is the right shape for several workers. For one instance it adds a second container and a timeout to tune, and a lease that expires is a guess that the worker is dead. With one process, "everything still `running` at boot is dead" is exact.
- **Cron timers in memory, database only for the definitions.** Simple, but a restart forgets what was due while the service was down, and leaves no record of it.
- **A `pending` state between "due" and "claimed".** It opened a window that needed its own rules for pause, delete, lateness and overlap. Inserting the row already claimed removes the window. It would come back with a limit on concurrent commands.

## Assumptions

Things the brief did not say.

- **Who calls the API.** Trusted callers only. There is no authentication, and the API runs shell commands by design. Compose publishes the port on `127.0.0.1` only.
- **One process per database file.** The brief says one instance. Nothing enforces it; a second process on the same file would mark the first one's runs `interrupted` while they are running.
- **A schedule without a timezone means UTC.** The brief lists a timezone as part of a schedule and does not say what happens without one. The service fills in `UTC`, never the machine's zone, and saves it on the schedule, so an export shows it. The zone is only used to read the cron expression; every time the service stores or returns is in UTC.
- **What a command can use.** The brief says a job is a command "available to the service". The image is Alpine with BusyBox `sh` and its tools, plus `bash` and `curl`. Nothing else is installed: no `python`, no `make`. A command still runs with `sh -c`, so one that needs bash syntax has to call `bash -c` or a script itself. A command that needs a missing program is saved as `failed` with exit code 127. Whoever runs the service adds what its jobs need to the image.
- **The service runs on Linux**, in the container. Killing a command together with the processes it started needs Unix process groups (`internal/executor/procgroup_unix.go`). The code also compiles on Windows, so that it can be built and unit-tested there, but that build is not meant to run jobs: on a timeout or shutdown it kills only the shell (`internal/executor/procgroup_other.go`).
- **What survives.** The database survives the loss of the process or the container while the volume is intact. It does not survive the loss of the disk.
- **Clock.** The system clock is roughly right and does not jump. A backwards jump delays runs. It cannot cause a second start: dispatch only ever moves `next_due_at` forward, and the unique constraint covers a resume or import after the jump for as long as the run's row is kept.
- **Thirty days of run history is enough** to find out why a run did not happen. `SCHEDULER_HISTORY_RETENTION` changes it.
- **Late is worse than never** past the grace period. A caller who wants the opposite can raise `SCHEDULER_GRACE`.
- **Skipping is the right answer to overlap.** Running two copies of the same job side by side is the less safe default.

## Known limits

- **A command that outlives the service.** In Docker, when the service dies the container stops and its commands die with it. Outside a container, a command can keep running after the service is killed and finish on its own; its run still says `interrupted`. In that case the next occurrence can start while the old command is still running, so the overlap rule is not kept after a kill of the service process alone.
- **Processes a command puts in the background** and leaves behind are not tracked. A timeout or shutdown kills the process group, but a process that left the group escapes. If such a process keeps the command's output open, the run is saved up to 2 seconds after the command itself ended, with those seconds counted in its duration; what the process prints after that is lost.
- **Output of an interrupted run is lost.** Output is held in memory until the command ends, so the run that was cut off by a crash, the one most worth investigating, has none.
- **Output makes the database larger.** A run keeps up to 16 KiB of it. A job that prints that much every second adds about 1.4 GB a day until the history retention removes it.
- **Output is readable by every caller**, like everything else in the API. A command that prints a secret puts it in the run history.
- **A result that cannot be saved.** If the database write after a command ends fails, the run stays `running` (and the schedule keeps being skipped) until the next restart marks it `interrupted`. The error is logged.
- **Deleted schedules stay in the database.** Delete is soft so that history stays readable; only runs are trimmed, never schedules.
- **Request bodies are limited to 1 MB.** An import is one request body (the JSON array that export returns), so a larger set of schedules has to be sent as several imports.
