# Second-opinion prompt: scheduler take-home design

How to use: paste everything below the line into another AI tool. Attach the brief PDF as well if the tool accepts files.

---

I'm doing a backend take-home exercise for a senior backend engineer role and I want a critical second opinion on my design before I write code. I have two candidate plans and a list of known problems. Please check them, look for what I missed, and tell me where you disagree. Search the web where it helps, and link the source for any claim about how a real system behaves.

## The brief (summary)

Build a small scheduling service: callers register jobs over HTTP, the service runs them when due. A job is an arbitrary command (shell command, script or binary). Time box is about 4 hours, 6 at most.

Must have:

- Create, list, read, pause, resume and delete schedules over HTTP. A schedule has a cron expression or interval, a command, a timezone, and optionally environment variables and a working directory.
- Run jobs when due. Save each run: when it was due, when it started, how long it took, the exit code, and whether it worked (exit code 0 is success).
- Run history per schedule through the API, paginated, newest first.
- Export and import schedules as JSON.
- Survive a restart. "Do not lose schedules, do not quietly run work twice."
- "Pick a guarantee - at-least-once or at-most-once. Write down which, and make the code match."
- One test that kills the service mid-run and shows the guarantee still holds.
- `docker compose up`, README, DESIGN.md (guarantee and why, two dropped designs, assumptions), a prompt log, full commit history, CI that runs the tests.

Explicitly out of scope: any UI, running on several machines ("assume one instance"), writing a cron parser, hosting.

How it is reviewed, most weight first: the stated guarantee is actually true and the kill test proves it; judgment in the decisions; tests aimed at the hard parts; honesty of the docs. The brief warns that the most common mistake is building more features.

Other things the brief says: the service will restart through deploys, crashes and "a machine disappearing mid-run", and "if a job does not run, or runs twice, someone has to find out why".

## Shared design (identical in both plans)

Stack:

- Go 1.22+, stdlib `net/http`, `log/slog`
- SQLite via `modernc.org/sqlite` (pure Go), WAL mode, `synchronous=FULL`, single write connection, database file on a named Docker volume
- `github.com/robfig/cron/v3` used only as a parser (`Schedule.Next(t)`), not its in-memory runner
- `time/tzdata` embedded so timezones work in a slim image
- Development machine is Windows; the service and tests run in Linux containers

Data:

- `schedules`: id, name, kind (cron or interval), expr, timezone, command, env JSON, workdir, paused, `next_due_at`, created_at, deleted_at
- `runs`: id, schedule_id, due_at, status, reason, started_at, finished_at, duration_ms, exit_code, output
- All times stored in UTC; the timezone is used only to compute the next due time

Flow:

1. Materialize: in one transaction, insert a `pending` run for the schedule's `next_due_at` (`ON CONFLICT DO NOTHING`) and advance `next_due_at`. A unique constraint makes creating the run row exactly-once.
2. Execute: commit `pending -> running` with `started_at`, and only then start the command. After the command exits, commit `succeeded` or `failed` with exit code, duration and output.
3. Recover: at boot, before the scheduler loop and the HTTP server start, handle every row still marked `running`. This step is the only real difference between Plan A and Plan B.

Policies:

- Commands run as `sh -c` with the schedule's env and working directory, in their own process group, with a max runtime of 1 hour; on timeout the group is killed and the run is `failed`
- Output is stdout and stderr combined, truncated at 64 KB
- Overlap: if the previous run of a schedule is still `running`, the new occurrence is recorded as `skipped`
- Interval schedules: next due time is the previous due time plus the interval, not the finish time
- Shutdown: SIGTERM stops the loop and waits up to 30 seconds for in-flight runs; compose sets `stop_grace_period` above that
- Orphans: compose uses `init: true` and `restart: unless-stopped`, so when the service dies the container and its child processes die with it
- Pause, resume, delete: an in-flight run finishes; resume does not backfill; delete is soft so history stays readable
- Import upserts by id, so importing twice does not duplicate
- No auth; the API runs shell commands by design, so a trusted network is assumed

Kill test (both plans): a Go integration test builds the real binary and runs it as a subprocess against a temp database, inside a Linux container, with one command (`docker compose run --rm test`). The scheduled command appends `start <run_id>` to a file, sleeps, then appends `end <run_id>`. The test waits for `start`, sends SIGKILL to the service, starts it again and checks the result.

## Plan A: at-least-once

Guarantee: every due occurrence of an active schedule is executed to a known exit at least once. If the service dies mid-run, the occurrence is re-run after restart as a new attempt. Each attempt is its own row with a reason, so a repeat is never quiet.

Specifics:

- `runs` has one row per attempt, with an `attempt` number; unique on (schedule_id, due_at, attempt)
- Recovery: each `running` row becomes `crashed`, and a new `pending` row with attempt + 1 is inserted in the same transaction
- Crash re-runs are capped at 3 attempts so a command that kills the service cannot loop forever
- Commands receive `SCHEDULER_RUN_ID` (stable across attempts) and `SCHEDULER_ATTEMPT` as an idempotency key
- Missed fires while down: run the most recent missed occurrence per schedule, record earlier ones as `missed`
- Kill test asserts: at least one `end` line for the killed occurrence; history shows attempt 1 `crashed` and attempt 2 `succeeded`

Known weaknesses:

- A repeat is only harmless if the command is idempotent, and the scheduler knows nothing about the command
- Any hard kill mid-run causes a partial run followed by a full run
- If an orphaned command survives the crash, the re-run means two copies run at once
- The guarantee has stated limits: the 3-attempt cap, and old missed occurrences that are not run

## Plan B: at-most-once (my current choice)

Guarantee: the command for a due occurrence is started at most once. The service commits `running` before it starts the command and never automatically re-runs a run whose outcome it does not know. If the service dies mid-run, the run is recorded as `interrupted` (outcome unknown) and is visible in the history; a person decides whether to run it again.

Specifics:

- `runs` has one row per occurrence; unique on (schedule_id, due_at)
- Recovery: each `running` row becomes `interrupted`, a terminal status; nothing is re-queued
- `pending` rows never started, so running them late is still at most once: run if at most 60 seconds late, otherwise mark `missed` (rows per schedule are capped after a long outage)
- No retries, because a retry runs a command more than once per occurrence
- Kill test asserts: exactly one `start` line for that run id, ever; the run is `interrupted` in the API; later occurrences run normally; no run is left `running` or `pending`

Known weaknesses:

- A hard kill mid-run means that occurrence's work may not have happened, and someone has to notice the `interrupted` row
- If an orphaned command survives and finishes, the history still says `interrupted`
- The whole guarantee depends on the `running` commit being durable before the command starts

Why I currently prefer B: the commands are arbitrary and the scheduler cannot assume they are safe to repeat, and B's claim has fewer conditions to prove in 4 hours.

## Designs already dropped

- Postgres queue with leases and heartbeats: over-engineering for one instance, where a single boot-time sweep is exact and a lease is a timeout guess
- In-memory cron timers with the database only for definitions: a restart loses fires with no record of what was missed

## Open decision: how the scheduler finds due jobs

Option 1, poll every second: query for schedules whose `next_due_at` has passed.

- Idle queries even when nothing is due (60 per minute against a local SQLite file)
- A job can start up to one second late
- With many workers on a shared database most polls find nothing; not relevant for one instance
- A tick that takes longer than the interval delays the following ticks

Option 2, sleep until the earliest due time, wake on any schedule change, never sleep longer than 30 seconds:

- Lost wake-up: a change arrives between "check the next due time" and "start sleeping"
- Forgotten wake-up: one code path (create, resume, import, delete) does not send the signal
- A system clock change during a long sleep makes it end at the wrong wall-clock time
- It still needs the fallback poll, because the wake-up signal alone is not trusted
- Harder to test: "a sooner job is added while sleeping" is timing-sensitive

What I found so far: APScheduler and Quartz sleep until the next due time and are woken on changes; Kubernetes CronJob checks periodically; Postgres queue libraries use a wake-up signal plus a 30 to 60 second fallback poll.

## Problems both options share

- Jobs that came due while the service was down need a rule for late runs (APScheduler calls it `misfire_grace_time`, Kubernetes calls it `startingDeadlineSeconds`)
- A long outage can produce a very large number of missed occurrences
- Daylight saving time can skip a due time or make it occur twice
- Exactly-once execution of an external command is not achievable: the service can crash before the command starts, mid-command, or after it exits and before the result is saved, and after restart all three look the same (a row marked `running`)

## What I want from you

1. Is Plan B the right choice for this brief, or would you pick Plan A? Argue against my current choice before you agree with it.
2. For the plan you would pick, is the stated guarantee actually true as designed? Name any crash window, race or ordering problem where it would be false.
3. Does the kill test prove the guarantee, or is there a way the test passes while the guarantee is broken?
4. Poll every second, or sleep until the next due time with a wake-up and a 30-second cap? Verify the problems listed for each and add any I missed.
5. Which requirements from the brief does the shared design miss or handle wrongly?
6. Which of my assumptions and defaults (60-second lateness limit, skip on overlap, no retries under at-most-once, no auth) would you challenge in a review?
7. What would you cut to fit 4 hours, and what must not be cut?

Please answer in that order, be specific, and say plainly where you are unsure.
