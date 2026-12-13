I would choose Go for building a dedicated task scheduler service because its multi-threaded runtime, predictable memory footprint, and single-binary deployment prevent timer drift and event-loop starvation under load.
While Node.js is great for lightweight, I/O-bound cron triggers inside an existing JavaScript stack, Go offers much stronger guarantees when scheduling precision, subprocess execution, and crash recovery matter.

Core Trade-Offs

Dimension Go Node.js
Concurrency & Timer Precision True multi-core parallelism via lightweight goroutines. CPU-heavy jobs or JSON parsing run on separate threads without delaying timer ticks. Single-threaded event loop. Any synchronous CPU work blocks the main thread, causing timer drift and missed or late job triggers.
Subprocess & Worker Management Native os/exec with context.Context makes spawning, streaming bounded output, and forcefully killing child processes (SIGKILL) straightforward and clean. Spawning processes via child_process works well, though heavy workloads require managing worker_threads or cluster processes, adding state complexity.
Memory & Footprint Compiles to a single static binary with low, predictable RAM usage (often tens of MBs) and minimal garbage collection pauses. Requires the V8 runtime and node_modules, resulting in higher baseline memory and potential heap fragmentation under heavy queue churn.
Embedded Storage (SQLite) Excellent support for in-process SQLite (both CGo and pure-Go drivers) with strict type safety for 64-bit integer timestamps and transactions. Strong SQLite libraries (like better-sqlite3), though synchronous SQLite calls run on the main event loop and must stay fast to avoid blocking timers.
Ecosystem & Speed to Build Mature libraries like robfig/cron and strong standard library HTTP/concurrency primitives (sync, time.Ticker). Fast initial prototyping with libraries like node-cron or distributed queue ecosystems like BullMQ when backed by Redis.

When to Choose Each

• Choose Go if: You are building a standalone scheduling daemon, need strict timing accuracy, run local commands/subprocesses, want zero-dependency container deployments, or need to handle thousands of concurrent jobs reliably. [1] (https://medium.com/@abubakr.sadiq/why-go-is-faster-than-node-js-a-practical-comparison-with-real-time-examples-6c36da82950d), [2] (https://algoroq.io/compare-tech/nodejs-vs-go/), [3] (https://kanopylabs.com/blog/go-vs-nodejs-which-backend-to-pick-for-your-startup)
• Choose Node.js if: Your team is already standardized on TypeScript/Node, the scheduler lives inside an existing web app, and the jobs are purely lightweight async I/O (such as firing outbound webhooks or database queries). [1] (https://algoroq.io/compare-tech/nodejs-vs-go/), [2] (https://kanopylabs.com/blog/go-vs-nodejs-which-backend-to-pick-for-your-startup)
Are you evaluating these for a single-node embedded scheduler or a distributed multi-worker setup, and what types of jobs (HTTP webhooks, shell commands, or internal functions) will it run?

Yes — this is a strong, well-scoped plan that directly addresses the brief's scoring rubric. Putting crash recovery and the kill test ahead of nice-to-haves avoids the exact trap the brief warns about ("building more features" at the expense of reliability).
A few targeted refinements will tighten up edge cases before you start coding:

1. Fix a subtle bug in the state diagram (pending -> running)

• Gap: Your diagram shows pending -> running (committed before spawn), and recovery says "Rows still pending never started, so they are simply run." However, your executor doesn't specify how pending rows are picked up after restart if the poll loop only looks at schedules.next_due_at <= now (which claim already advanced).
• Fix: Have the tick loop query runs WHERE state = 'pending' and execute them, rather than tying execution directly to the claim step. That makes normal execution and post-crash pending recovery use the exact same code path.

2. Align the kill test with child-process cleanup

• Gap: Under "Known gap" you note that outside Docker, a killed service can leave slow-job.js running—which means in kill.test.ts on Linux (kill -9 on the process group), if the child wasn't spawned in the same process group or detached properly, the orphaned slow-job.js could finish writing end on its own and pollute your marker file assertion.
• Fix: In kill.test.ts, explicitly verify that the test harness kills both the server PID and any child slow-job.js PID before restarting the server, or spawn the server in its own process group (detached: true) without detaching its children so process.kill(-server.pid, 'SIGKILL') reliably terminates the whole tree on Linux.

3. Tighten up three schema & SQLite details

• SQLite pragmas: Ensure src/db.ts explicitly sets PRAGMA journal_mode = WAL, PRAGMA synchronous = FULL, and PRAGMA busy_timeout = 5000 on startup so a sudden SIGKILL doesn't lose committed running rows in OS page cache.
• Output truncation: Cap output (e.g., first/last 64 KB) in executor.ts so a noisy command doesn't bloat SQLite or cause OOM during GET /schedules/:id/runs.
• Timestamps: Store due_at and started_at as ISO-8601 UTC strings with fixed millisecond padding (e.g., new Date().toISOString()), so SQLite's ORDER BY due_at DESC, id DESC sorts lexicographically without edge cases.

4. Double-check DESIGN.md alignment with the rubric

• Dropped designs: Make sure your defense of dropping per-schedule in-memory timers (loses timer state on restart, drifts under event-loop load) and Postgres/Redis queue (violates the single-instance/no-external-infra constraint and adds operational overhead for a local service) ties directly back to your at-least-once guarantee and single-container requirement.
• Pause behavior: Document what happens when a schedule is paused and later resumed—specifically whether next_due_at recalculates from resume time or triggers the missed-while-down rule.
Would you like me to generate:

# Second-opinion prompt: scheduler take-home design How to use: paste everything below the line into another AI tool. Attach the brief PDF as well if the tool accepts files. --- I'm doing a backend take-home exercise for a senior backend engineer role and I want a critical second opinion on my design before I write code. I have two candidate plans and a list of known problems. Please check them, look for what I missed, and tell me where you disagree. Search the web where it helps, and link the source for any claim about how a real system behaves. ## The brief (summary) Build a small scheduling service: callers register jobs over HTTP, the service runs them when due. A job is an arbitrary command (shell command, script or binary). Time box is about 4 hours, 6 at most. Must have: - Create, list, read, pause, resume and delete schedules over HTTP. A schedule has a cron expression or interval, a command, a timezone, and optionally environment variables and a working directory. - Run jobs when due. Save each run: when it was due, when it started, how long it took, the exit code, and whether it worked (exit code 0 is success). - Run history per schedule through the API, paginated, newest first. - Export and import schedules as JSON. - Survive a restart. "Do not lose schedules, do not quietly run work twice." - "Pick a guarantee - at-least-once or at-most-once. Write down which, and make the code match." - One test that kills the service mid-run and shows the guarantee still holds. - `docker compose up`, README, DESIGN.md (guarantee and why, two dropped designs, assumptions), a prompt log, full commit history, CI that runs the tests. Explicitly out of scope: any UI, running on several machines ("assume one instance"), writing a cron parser, hosting. How it is reviewed, most weight first: the stated guarantee is actually true and the kill test proves it; judgment in the decisions; tests aimed at the hard parts; honesty of the docs. The brief warns that the most common mistake is building more features. Other things the brief says: the service will restart through deploys, crashes and "a machine disappearing mid-run", and "if a job does not run, or runs twice, someone has to find out why". ## Shared design (identical in both plans) Stack: - Go 1.22+, stdlib `net/http`, `log/slog` - SQLite via `modernc.org/sqlite` (pure Go), WAL mode, `synchronous=FULL`, single write connection, database file on a named Docker volume - `github.com/robfig/cron/v3` used only as a parser (`Schedule.Next(t)`), not its in-memory runner - `time/tzdata` embedded so timezones work in a slim image - Development machine is Windows; the service and tests run in Linux containers Data: - `schedules`: id, name, kind (cron or interval), expr, timezone, command, env JSON, workdir, paused, `next_due_at`, created_at, deleted_at - `runs`: id, schedule_id, due_at, status, reason, started_at, finished_at, duration_ms, exit_code, output - All times stored in UTC; the timezone is used only to compute the next due time Flow: 1. Materialize: in one transaction, insert a `pending` run for the schedule's `next_due_at` (`ON CONFLICT DO NOTHING`) and advance `next_due_at`. A unique constraint makes creating the run row exactly-once. 2. Execute: commit `pending -> running` with `started_at`, and only then start the command. After the command exits, commit `succeeded` or `failed` with exit code, duration and output. 3. Recover: at boot, before the scheduler loop and the HTTP server start, handle every row still marked `running`. This step is the only real difference between Plan A and Plan B. Policies: - Commands run as `sh -c` with the schedule's env and working directory, in their own process group, with a max runtime of 1 hour; on timeout the group is killed and the run is `failed` - Output is stdout and stderr combined, truncated at 64 KB - Overlap: if the previous run of a schedule is still `running`, the new occurrence is recorded as `skipped` - Interval schedules: next due time is the previous due time plus the interval, not the finish time - Shutdown: SIGTERM stops the loop and waits up to 30 seconds for in-flight runs; compose sets `stop_grace_period` above that - Orphans: compose uses `init: true` and `restart: unless-stopped`, so when the service dies the container and its child processes die with it - Pause, resume, delete: an in-flight run finishes; resume does not backfill; delete is soft so history stays readable - Import upserts by id, so importing twice does not duplicate - No auth; the API runs shell commands by design, so a trusted network is assumed Kill test (both plans): a Go integration test builds the real binary and runs it as a subprocess against a temp database, inside a Linux container, with one command (`docker compose run --rm test`). The scheduled command appends `start <run_id>` to a file, sleeps, then appends `end <run_id>`. The test waits for `start`, sends SIGKILL to the service, starts it again and checks the result. ## Plan A: at-least-once Guarantee: every due occurrence of an active schedule is executed to a known exit at least once. If the service dies mid-run, the occurrence is re-run after restart as a new attempt. Each attempt is its own row with a reason, so a repeat is never quiet. Specifics: - `runs` has one row per attempt, with an `attempt` number; unique on (schedule_id, due_at, attempt) - Recovery: each `running` row becomes `crashed`, and a new `pending` row with attempt + 1 is inserted in the same transaction - Crash re-runs are capped at 3 attempts so a command that kills the service cannot loop forever - Commands receive `SCHEDULER_RUN_ID` (stable across attempts) and `SCHEDULER_ATTEMPT` as an idempotency key - Missed fires while down: run the most recent missed occurrence per schedule, record earlier ones as `missed` - Kill test asserts: at least one `end` line for the killed occurrence; history shows attempt 1 `crashed` and attempt 2 `succeeded` Known weaknesses: - A repeat is only harmless if the command is idempotent, and the scheduler knows nothing about the command - Any hard kill mid-run causes a partial run followed by a full run - If an orphaned command survives the crash, the re-run means two copies run at once - The guarantee has stated limits: the 3-attempt cap, and old missed occurrences that are not run ## Plan B: at-most-once (my current choice) Guarantee: the command for a due occurrence is started at most once. The service commits `running` before it starts the command and never automatically re-runs a run whose outcome it does not know. If the service dies mid-run, the run is recorded as `interrupted` (outcome unknown) and is visible in the history; a person decides whether to run it again. Specifics: - `runs` has one row per occurrence; unique on (schedule_id, due_at) - Recovery: each `running` row becomes `interrupted`, a terminal status; nothing is re-queued - `pending` rows never started, so running them late is still at most once: run if at most 60 seconds late, otherwise mark `missed` (rows per schedule are capped after a long outage) - No retries, because a retry runs a command more than once per occurrence - Kill test asserts: exactly one `start` line for that run id, ever; the run is `interrupted` in the API; later occurrences run normally; no run is left `running` or `pending` Known weaknesses: - A hard kill mid-run means that occurrence's work may not have happened, and someone has to notice the `interrupted` row - If an orphaned command survives and finishes, the history still says `interrupted` - The whole guarantee depends on the `running` commit being durable before the command starts Why I currently prefer B: the commands are arbitrary and the scheduler cannot assume they are safe to repeat, and B's claim has fewer conditions to prove in 4 hours. ## Designs already dropped - Postgres queue with leases and heartbeats: over-engineering for one instance, where a single boot-time sweep is exact and a lease is a timeout guess - In-memory cron timers with the database only for definitions: a restart loses fires with no record of what was missed ## Open decision: how the scheduler finds due jobs Option 1, poll every second: query for schedules whose `next_due_at` has passed. - Idle queries even when nothing is due (60 per minute against a local SQLite file) - A job can start up to one second late - With many workers on a shared database most polls find nothing; not relevant for one instance - A tick that takes longer than the interval delays the following ticks Option 2, sleep until the earliest due time, wake on any schedule change, never sleep longer than 30 seconds: - Lost wake-up: a change arrives between "check the next due time" and "start sleeping" - Forgotten wake-up: one code path (create, resume, import, delete) does not send the signal - A system clock change during a long sleep makes it end at the wrong wall-clock time - It still needs the fallback poll, because the wake-up signal alone is not trusted - Harder to test: "a sooner job is added while sleeping" is timing-sensitive What I found so far: APScheduler and Quartz sleep until the next due time and are woken on changes; Kubernetes CronJob checks periodically; Postgres queue libraries use a wake-up signal plus a 30 to 60 second fallback poll. ## Problems both options share - Jobs that came due while the service was down need a rule for late runs (APScheduler calls it `misfire_grace_time`, Kubernetes calls it `startingDeadlineSeconds`) - A long outage can produce a very large number of missed occurrences - Daylight saving time can skip a due time or make it occur twice - Exactly-once execution of an external command is not achievable: the service can crash before the command starts, mid-command, or after it exits and before the result is saved, and after restart all three look the same (a row marked `running`) ## What I want from you 1. Is Plan B the right choice for this brief, or would you pick Plan A? Argue against my current choice before you agree with it. 2. For the plan you would pick, is the stated guarantee actually true as designed? Name any crash window, race or ordering problem where it would be false. 3. Does the kill test prove the guarantee, or is there a way the test passes while the guarantee is broken? 4. Poll every second, or sleep until the next due time with a wake-up and a 30-second cap? Verify the problems listed for each and add any I missed. 5. Which requirements from the brief does the shared design miss or handle wrongly? 6. Which of my assumptions and defaults (60-second lateness limit, skip on overlap, no retries under at-most-once, no auth) would you challenge in a review? 7. What would you cut to fit 4 hours, and what must not be cut? Please answer in that order, be specific, and say plainly where you are unsure.

11 December 2026
Here is a direct, critical review of your design against the take-home constraints and how real-world schedulers behave.

1. Plan B vs. Plan A: The Case for Plan A, and Why I Still Pick Plan B

The case against Plan B (and for Plan A):
In real-world operations, most scheduled jobs are intended to succeed (database backups, report generation, cleanup scripts, webhook polls). Under Plan B, if a host reboots during a deploy right as a nightly billing export kicks off, the job silently becomes interrupted and never runs unless a human is actively watching the API or polling for non-terminal/interrupted states—which defeats the purpose of an automated scheduler. Furthermore, Plan A forces you to model attempts (attempt counter, idempotency keys passed via env vars), which demonstrates deeper systems-engineering maturity to a senior interviewer. If a job must be at-most-once, a caller can inspect SCHEDULER_ATTEMPT=1 and exit early, whereas Plan B gives callers no way to opt into recovery.
Why Plan B is still the right choice for this brief:

1. Arbitrary commands are unsafe to replay. Because the brief explicitly states a job is an arbitrary shell command, script, or binary, the scheduler has zero visibility into side effects (e.g., curl -X POST .../charge, rm -rf, sending an email). Replaying an unknown command after a crash violates "do not quietly run work twice" in spirit if not in letter.
2. Plan A's guarantee has subtle cracks. As you noted, Plan A isn't actually unconditional at-least-once—it's "at-least-once up to 3 attempts, and only for the most recent missed fire." Under a 4-hour time box, defending those caveats while proving crash-loop safety takes time away from core polish.
3. Cleanliness of proof. Plan B's invariant is binary and unambiguous: running is committed before exec.Command.Start(), and running is never re-executed. That maps cleanly to both code and tests.

4. Is Plan B's Guarantee Actually True as Designed?

Mostly yes, with three subtle edge cases where the guarantee or auditability breaks down:

1. The "Ghost Process" outside Docker (compose vs. bare binary):
   In Docker with init: true (Tini), SIGKILL to the container PID 1 kills the entire container PID namespace, so the child process dies too. However, if someone runs the Go binary directly on a host (or during a deploy without container teardown) and sends SIGKILL to the Go process, the child process group survives as an orphan, finishes its work, and your DB still marks it interrupted. Mitigation: Document explicitly in DESIGN.md that process-tree cleanup on SIGKILL relies on the container PID namespace (init: true), and use Pdeathsig: syscall.SIGKILL on Linux SysProcAttr as defense-in-depth when the parent thread dies.
2. Pending rows left behind on crash:
   Your flow has two transactions: Materialize (pending) and Execute (pending -> running). If the service crashes between those two transactions, a row stays pending. On boot, your Plan B says: "run if at most 60 seconds late, otherwise mark missed." Make sure your boot recovery handles both running rows (mark interrupted) and pending rows (run if within grace window, else mark missed), before the tick loop starts. If the tick loop starts concurrently with recovery, both could try to pick up the same pending row.
3. SQLite fsync durability in Docker Desktop (Windows host):
   You noted your dev machine is Windows running Linux containers. In Docker Desktop (WSL2), synchronous=FULL inside the container calls fsync() on the Linux virtual filesystem, which is durable across container SIGKILL, though WSL2's virtual disk caching can theoretically lose writes on a Windows host bluescreen. For the brief's SIGKILL test inside Linux containers, WAL + synchronous=FULL is completely sound—just make sure PRAGMA synchronous=FULL is set via the DSN (\_pragma=synchronous(FULL)), because in SQLite WAL mode defaults to synchronous=NORMAL unless explicitly overridden, and NORMAL does not fsync every transaction commit.

4. Does the Kill Test Prove the Guarantee, or Can It False-Pass?

Your kill test is strong, but there is one way it can false-pass and one missing check:
• The false-pass: If your code accidentally starts the command before committing running to SQLite, and the test sends SIGKILL immediately after seeing start <run_id> in the file, the DB row might still be pending (or not exist yet). Upon restart, your recovery logic sees a pending row (not running), executes it within the 60s grace window, and writes a second start <run_id> line—which would catch the bug! However, if the test took >60 seconds or the row wasn't materialized yet, it wouldn't.
• What to add to the kill test to make it airtight: 1. Test the "crash before Start()" window too: In addition to killing after start <run_id> is written, verify that a running row committed right before a crash never executes twice, and assert the DB state while the service is dead (between SIGKILL and restart) actually shows status = 'running' in SQLite. Checking the SQLite file directly while the process is dead proves the running state was durably flushed before the child ran. 2. Verify no orphan child survived: Assert that the PID of the child process no longer exists after SIGKILL (or that the file does not receive end <run_id> after the sleep duration elapses).

4. Poll Every 1 Second vs. Sleep-Until-Next-Due + Wake-Up

Your analysis of both options is accurate. Here is verification against real systems and what you missed:
• Verification of real systems:
• APScheduler and Quartz indeed compute the earliest next_run_time, sleep on a condition/event variable, and signal that condition whenever a job is added, modified, or resumed.
• Kubernetes CronJob controller uses a periodic sync loop (defaulting to checking schedules every 10 seconds in the controller manager) rather than per-job sleep timers.
• Postgres job queues like River and Oban combine LISTEN/NOTIFY wake-ups with a periodic fallback poll (typically 1s–30s) because notifications are ephemeral and missed if a connection blips.
• What you missed in the comparison:
• Clock jumps (NTP / VM pause): In Go, time.NewTimer(d) and time.Sleep(d) use the monotonic clock (time.Now() strips monotonic readings only on serialization/truncation). If a laptop sleeps or a VM pauses for 5 minutes, a monotonic sleep of 30 seconds will pause during VM suspension and wake up late, whereas a 1-second time.Ticker fires immediately once the VM resumes.
• SQLite overhead at 1 poll/sec: On a local Docker volume with WAL mode, SELECT ... WHERE paused = 0 AND deleted_at IS NULL AND next_due_at <= ? against an index takes < 0.1 ms and ~0% CPU. 60 queries/minute is negligible for SQLite.
• Testing complexity: A 1-second poll loop (with a configurable poll interval, e.g. 100ms in tests, 1s in prod) has zero lost-wakeup races and requires no channel fan-out across HTTP handlers.
Verdict: Pick Option 1 (1-second poll, configurable via env var/flag). Option 2 is classic premature optimization for a single-instance SQLite service and introduces concurrency bugs you don't need in a 4-hour build.

5. What the Shared Design Misses or Handles Wrongly

Checking line-by-line against your brief summary:

1. Timezone + Interval schedules (every 1h across DST):
   You wrote: "Interval schedules: next due time is the previous due time plus the interval, not the finish time." In Go, t.Add(time.Hour) adds exact elapsed time (UTC), which works cleanly for intervals. However, for cron schedules, ensure you convert t into the schedule's \*time.Location before calling sched.Next(tInLoc) (note: robfig/cron/v3 respects the time.Location of the time.Time argument passed to Next(t)). Also validate time.LoadLocation(tz) at schedule creation/import time and reject invalid IANA names with 400 Bad Request.
2. Import upserting next_due_at and paused:
   The brief requires "Export and import schedules as JSON." When importing a schedule that already exists (upsert by id):
   • Do not overwrite next_due_at with a stale exported timestamp from days ago (which would trigger a burst of missed runs). Recompute next_due_at from now if it's a new schedule or if its cron/interval/timezone changed.
   • Decide and document what happens to deleted_at on import (e.g., importing a previously soft-deleted ID either restores it with deleted_at = NULL or returns 409 Conflict).
3. Pagination determinism:
   The brief asks for "Run history per schedule through the API, paginated, newest first." Ordering only by due_at DESC or started_at DESC can have ties (e.g., rapid manual triggers or short intervals). Always tie-break with ORDER BY due_at DESC, id DESC (using a monotonic ID like ULID or auto-incrementing integer).
4. Long outage row explosion:
   You noted: "a long outage can produce a very large number of missed occurrences." Make sure your materialization loop does not loop 10,000 times inserting 10,000 missed rows if a every-minute job was down for a week. Instead, record at most one summary missed row (or cap at e.g. 10–50 rows) and fast-forward next_due_at directly to the first occurrence > now (or the single most recent occurrence if within the 60s grace window).
5. Output capture & UTF-8 / binary safety:
   Truncating arbitrary command output at 64 KB mid-multi-byte UTF-8 character can produce invalid UTF-8, which causes encoding/json in Go to replace bytes with \ufffd (which is fine) or break clients. More importantly, cap the buffer in memory during execution (io.LimitWriter or a ring/capped buffer) rather than reading 500 MB into RAM and truncating before the SQLite INSERT.

6. Assumptions & Defaults Worth Challenging in a Review

If I were reviewing your DESIGN.md, here is what I would push back on:
• The 60-second lateness limit (misfire_grace_time):
60 seconds is completely reasonable for frequent jobs (every minute/5 minutes), but for a daily or weekly job, a 90-second container deploy means the daily job is silently skipped (missed). Better default: Make the grace window configurable per schedule (defaulting to 60s, or 0 = run immediately regardless of lateness) or at least call out this trade-off explicitly in DESIGN.md.
• Skip on overlap:
Good default, provided you still advance next_due_at and record a skipped row in runs (which you do!). Reviewers love seeing skipped recorded rather than silent drops, because the brief specifically says: "if a job does not run, or runs twice, someone has to find out why."
• No retries under at-most-once:
I agree with no automatic retries under Plan B. However, be prepared for a reviewer to ask: "What if a caller wants to manually re-run an interrupted or failed job?" You don't need to build a /retry endpoint to stay within 4 hours, just mention in DESIGN.md that manual re-triggering (creating a one-off run or POST /schedules/{id}/trigger) is the clean human-in-the-loop path for at-most-once systems.
• No auth:
Completely fine for a 4-hour take-home as long as DESIGN.md explicitly states the threat model (trusted internal network / sidecar / reverse proxy handles auth, as executing arbitrary sh -c is RCE by design).

7. What to Cut vs. What Must Not Be Cut (for a 4-Hour Budget)

Must NOT Be Cut (Highest Review Weight)

1. The two-phase DB state machine (Materialize -> Commit running -> Exec -> Commit terminal) with WAL + synchronous=FULL + single writer connection (SetMaxOpenConns(1)).
2. Boot recovery sweep (turning running -> interrupted and handling stale pending rows before starting the HTTP server or scheduler loop).
3. The SIGKILL integration test running inside docker compose proving at-most-once execution and clean recovery.
4. Full auditability in runs: Every non-run (missed, skipped, interrupted) gets a row with a clear reason field so an operator can answer "why didn't my job run?"
5. Honest, crisp DESIGN.md + clean git commits + working docker compose up & CI.

Cut Immediately to Save Time

1. Sleep-until-next-due + wake-up channels: Use a simple time.NewTicker (1s in prod, 50ms in tests). Saves 30–45 minutes of concurrency boilerplate and flaky tests.
2. Fancy pagination: Use simple limit & offset (or opaque cursor on (due_at, id))—don't spend more than 10 minutes on pagination.
3. Complex export/import conflict modes: Support a straightforward JSON array of schedules (GET /schedules/export, POST /schedules/import) with simple upsert-by-ID and next_due_at recalculation.
4. Custom metrics / Prometheus: Stick to structured log/slog JSON logs with schedule_id, run_id, and status—no /metrics endpoint is required by the brief.

Where I Am Unsure

• Windows Docker Desktop + Named Volume SIGKILL behavior: While init: true in Compose reliably kills child processes inside Linux containers on SIGKILL, Docker Desktop for Windows runs inside a Hyper-V/WSL2 utility VM. Everything in your Linux container tests will behave identically to native Linux, except file permissions on bind-mounted host directories if you mount local paths instead of a named Docker volume—sticking to a named volume (as you planned) avoids Windows NTFS/9p filesystem locking quirks with SQLite WAL files.
Would you like to:
Review the exact SQLite schema and PRAGMA DSN string for modernc.org/sqliteWalk through the state transition edge cases (e.g., deleting or pausing a schedule while a pending row exists)Tighten the SIGKILL test structure so it runs fast and deterministically in CI
Try without personalization
Backend Take-Home Brief v6.pdf
PDF
11 December 2026
Having read the full PDF brief directly, there are five specific requirements and nuances in the actual document that were either omitted or slightly misframed in your summary—and several of them affect what you should build and document:

1. Output Capture Is a "Nice to Have," Not a "Must Have"

• What the PDF says: Under Must have, you only need to save: when it was due, when it started, how long it took, the exit code, and whether it worked (exit code 0 is success; anything else is a failure). Under Nice to have, it lists: "Capture the command's output and make it readable through the API".
• Impact on your design: Your 64 KB output capture is great to keep if it takes 15 minutes (io.LimitWriter), but don't let output truncation, UTF-8 edge cases, or output pagination eat into your 4–6 hour budget. If time gets tight, cut output capture or keep it minimal.

2. Required Directory Name & Exact Metadata in llm-log/

• What the PDF says:
• Put your prompts in a folder specifically named llm-log/, unedited, including prompts that failed.
• "For each one, note which commit came out of it".
• Include "one line on how long you spent".
• Look at Section 5 (How we review it): "Working with AI — What the log shows: where you pushed back on the model instead of taking the first answer".
• Impact on your workflow: Make sure you save this very conversation (and any places where you push back on my recommendations!) into llm-log/ unedited, annotate each entry with the resulting git commit hash, and include your total time spent.

3. Required README.md Section: "What I did not finish"

• What the PDF says: README.md must explicitly contain a section titled "What I did not finish" covering what you would do next.
• Impact on your design: Any "Nice to have" items you skip (/healthz, /metrics, retries with backoff, chaos mode) plus known edge cases (e.g., manual re-trigger endpoint for interrupted runs, per-schedule misfire grace window) belong directly in this section.

4. Notice the Two High-Value "Nice to Haves" If You Finish Early

• What the PDF says: 1. "Retries when a command fails, with a backoff you can explain" — Note the wording: when a command fails (i.e., exits non-zero), which is distinct from crashing mid-run! Even under Plan B (at-most-once per crash/unknown outcome), you could optionally allow max_retries on known non-zero exit codes, OR explicitly explain in DESIGN.md why you omitted automatic retries to keep the at-most-once invariant crystal clear. 2. "A chaos mode that restarts the service and makes commands fail at random. Bugs it found, and you fixed, are the best thing you can show us" — This is huge signal from the author. Even a lightweight chaos test (e.g., running 20 rapid schedules while randomly sending SIGKILL 3–4 times and asserting zero duplicate start <run_id> lines and zero lost schedules) directly hits two review criteria: Does it hold when it breaks and Tests.

5. Section 7: There Is a Live Walkthrough That Counts as Much as the Code

• What the PDF says: "After we read your submission we will set up a walkthrough: you show the service, take us through DESIGN.md, and answer questions. It counts as much as the code".
• Impact on your design: This reinforces choosing Plan B + 1-second poll loop. Every line of code and every state transition will be small, obvious, and easy for you to walk through live under questioning without getting tripped up by subtle channel/wake-up concurrency bugs.

Summary of Adjustments to Your Plan

Everything else in your original design aligns remarkably well with the brief. Just make sure you:

1. Create llm-log/ right now and log prompts unedited with commit hashes and total time spent.
2. Include the exact "What I did not finish" heading in README.md.
3. Include two dropped designs in DESIGN.md (your Postgres leases/heartbeats and in-memory cron timers fit this requirement directly).
4. Keep scope tight around the SIGKILL kill test and state durability—and if you have 30 minutes left at the end, add a multi-kill chaos test rather than adding API endpoints.
   If you'd like, we can:
   • Draft the exact SQLite schema and PRAGMA setup (WAL + synchronous=FULL)
   • Design a fast, deterministic kill test + multi-kill chaos test in Go
   • Outline DESIGN.md so it directly hits every rubric item in Section 5
   •
   Your upload·Only you can see this
   Backend Take-Home Brief v6.pdf
   Page 2
   •
   Your upload·Only you can see this
   Backend Take-Home Brief v6.pdf
   Page 3
   •
   Your upload·Only you can see this
   Backend Take-Home Brief v6.pdf
   Page 1
   If you'd like, we can:
   • Draft the exact SQLite schema and PRAGMA setup (WAL + synchronous=FULL)
   • Design a fast, deterministic kill test + multi-kill chaos test in Go
   • Outline DESIGN.md so it directly hits every rubric item in Section 5
   11 December 2026
   Here is all three: the SQLite setup, the kill + chaos test architecture, and a DESIGN.md outline tailored to the rubric.

5. SQLite Schema & PRAGMA Setup (modernc.org/sqlite)

In modernc.org/sqlite, passing PRAGMAs in the DSN ensures every connection gets them automatically. Even with SetMaxOpenConns(1), setting them via \_pragma= is cleaner and avoids PRAGMA journal_mode transaction errors.

Connection Setup (Go)

go
dsn := fmt.Sprintf(
"file:%s?\_pragma=journal_mode(WAL)&\_pragma=synchronous(FULL)&\_pragma=busy_timeout(5000)&\_pragma=foreign_keys(ON)&\_txlock=immediate",
dbPath,
)
db, err := sql.Open("sqlite", dsn)
if err != nil {
return err
}
db.SetMaxOpenConns(1) // Serializes writes in Go; avoids SQLITE_BUSY under load
db.SetMaxIdleConns(1)
Use code with caution.
Why \_txlock=immediate matters: In WAL mode, BEGIN defaults to DEFERRED (read transaction until first write). \_txlock=immediate turns db.BeginTx into BEGIN IMMEDIATE, guaranteeing exclusive write lock acquisition up front.

Schema (schema.sql)

Store timestamps as UTC epoch milliseconds (INTEGER) so sorting, comparisons, and pagination have zero ISO-8601 string formatting quirks.
sql
CREATE TABLE IF NOT EXISTS schedules (
id TEXT PRIMARY KEY,
name TEXT NOT NULL,
kind TEXT NOT NULL CHECK (kind IN ('cron', 'interval')),
expr TEXT NOT NULL,
timezone TEXT NOT NULL DEFAULT 'UTC',
command TEXT NOT NULL,
env_json TEXT NOT NULL DEFAULT '{}',
workdir TEXT NOT NULL DEFAULT '',
paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
next_due_at INTEGER NOT NULL, -- UTC epoch ms
created_at INTEGER NOT NULL, -- UTC epoch ms
deleted_at INTEGER -- NULL if active; UTC epoch ms if soft-deleted
);

CREATE INDEX IF NOT EXISTS idx_schedules_due
ON schedules (next_due_at)
WHERE deleted_at IS NULL AND paused = 0;

CREATE TABLE IF NOT EXISTS runs (
id TEXT PRIMARY KEY,
schedule_id TEXT NOT NULL REFERENCES schedules(id),
due_at INTEGER NOT NULL, -- UTC epoch ms
status TEXT NOT NULL CHECK (status IN (
'pending', 'running', 'succeeded', 'failed',
'interrupted', 'missed', 'skipped'
)),
reason TEXT NOT NULL DEFAULT '',
started_at INTEGER,
finished_at INTEGER,
duration_ms INTEGER,
exit_code INTEGER,
output TEXT NOT NULL DEFAULT '',
UNIQUE (schedule_id, due_at)
);

CREATE INDEX IF NOT EXISTS idx_runs_schedule_history
ON runs (schedule_id, due_at DESC, id DESC);
Use code with caution.

2. Fast, Deterministic Kill Test + Multi-Kill Chaos Test

A. Deterministic SIGKILL Test (kill_test.go)

To make it fast (< 2 seconds) and immune to sleep-timing flakes, use file-based synchronization instead of fixed sleeps:

1. Build the real binary once in TestMain (go build -o /tmp/scheduler ./cmd/scheduler).
2. Start the server with SCHEDULER_POLL_INTERVAL=50ms and a temp SQLite path.
3. Create a schedule (interval: "100ms") whose command is:sh
   printf "start %s\n" "$SCHEDULER_RUN_ID" >> "$MARKER_FILE"
   touch "$READY_TO_KILL_FILE"
sleep 5
printf "end %s\n" "$SCHEDULER_RUN_ID" >> "$MARKER_FILE"
   Use code with caution.
   (Pass SCHEDULER_RUN_ID in the child environment so the test can correlate exact runs.)
4. Wait for $READY_TO_KILL_FILE (poll every 10ms, timeout 3s). At this exact instant:
   • running has been durably committed to SQLite.
   • The child process has started and written start <run_id>.
   • The child has not finished.
5. Send syscall.SIGKILL (cmd.Process.Kill()) to the scheduler process and wait for exit.
6. Inspect SQLite directly while the server is dead:
   • Open the SQLite file read-only from the test process and assert the run row has status = 'running' and exit_code IS NULL.
   • Sleep 150ms and assert the child PID is dead (no end <run_id> appears).
7. Restart the scheduler binary against the same SQLite DB.
8. Assert recovery & forward progress:
   • Query the API (GET /schedules/{id}/runs): the killed run_id now has status == "interrupted" and a non-empty reason.
   • Subsequent occurrences run and reach status == "succeeded".
   • Read $MARKER_FILE: the killed run_id appears at most once in a start line and zero times in an end line.

B. Lightweight Multi-Kill Chaos Test (chaos_test.go)

Directly addresses the brief's "A chaos mode that restarts the service and makes commands fail at random. Bugs it found, and you fixed, are the best thing you can show us":

1. Register 5 schedules (interval: "100ms"), where each command appends start <run_id> to a shared log, sleeps 30ms, and exits 0 (or exits 1 20% of the time).
2. Run a loop for 3 seconds that randomly sends SIGKILL to the scheduler every 250ms–400ms and immediately restarts it.
3. Stop killing, let the service settle for 300ms, and assert four invariants across the entire database and marker file:
   • At-most-once invariant: Zero duplicate start <run_id> entries exist in the marker file.
   • No stuck states: Zero rows in runs have status IN ('pending', 'running').
   • Audit completeness: Every row in runs with status interrupted, missed, or skipped has a non-empty reason.
   • No lost schedules: All 5 schedules remain active and have succeeded runs after the final restart.

4. DESIGN.md Outline (Mapped to Section 5 Review Rubric)

Keep DESIGN.md concise (~1–2 pages) so a reviewer can read it in 4 minutes before your walkthrough:
markdown

# DESIGN.md

## 1. Guarantee: At-Most-Once Execution

- **Claim:** For any scheduled occurrence `(schedule_id, due_at)`, the configured command is started at most once (`0` or `1` times), never silently re-executed after a crash or restart.
- **Why At-Most-Once over At-Least-Once:** Commands are arbitrary shell commands/binaries with unknown side effects (non-idempotent HTTP calls, file mutations). Replaying an unknown command after a crash risks double-execution ("do not quietly run work twice").
- **How the Code Enforces It:**
  1. Unique constraint `UNIQUE(schedule_id, due_at)` prevents duplicate materialization.
  2. State transition `pending -> running` is committed with `synchronous=FULL` and `WAL` _before_ `exec.Command.Start()`.
  3. Boot recovery runs before the HTTP listener or poll loop starts: any `running` row transitions to terminal `interrupted` ("service restarted while run was in progress; outcome unknown").

## 2. State Machine & Auditability ("Why didn't my job run?")

- Include a compact ASCII diagram:
  `pending -> running -> succeeded | failed | interrupted`
  `pending -> missed | skipped`
- Explain every non-success state (`interrupted`, `missed`, `skipped`, `failed`) and how operators inspect them via `GET /schedules/{id}/runs`.

## 3. Two Dropped Designs

- **Dropped Design 1: Postgres / Multi-Worker Queue with Leases & Heartbeats**
  - _Why dropped:_ Brief specifies single-instance deployment. Leases introduce timeout tuning (false positives on GC/load pauses vs. slow failover) where a single boot-time recovery sweep is exact and deterministic.
- **Dropped Design 2: In-Memory Cron Timers (`robfig/cron` runner) + DB Definitions**
  - _Why dropped:_ In-memory timers lose track of occurrences due during downtime and cannot distinguish a crash mid-run from a job that never started.

## 4. Assumptions & Trade-Offs (What the Brief Left Open)

- **Misfire grace window (`60s`):** Stale `pending` rows recovered at boot run if `<= 60s` late; otherwise marked `missed` (prevents thundering herd after a multi-hour outage, capping missed records to 1 summary entry per outage).
- **Overlap policy (`skip`):** If a schedule's previous run is still `running`, the new due occurrence is recorded as `skipped` rather than queued concurrently.
- **Polling (`1s` ticker) vs. sleep-until-next-due:** Local SQLite indexed query takes <0.1ms; avoids lost-wakeup concurrency bugs and monotonic clock drift across VM pauses.
- **Process cleanup (`init: true` + process groups):** Subprocesses run in their own PGID (`Setpgid: true`) so timeouts kill child trees cleanly; container `init: true` ensures `SIGKILL` to the container reaps child processes.
- **No auth & trusted network:** Executing arbitrary `sh -c` is RCE by design; auth is assumed at the network/proxy layer.
  Use code with caution.
  If you want to keep moving into implementation, we can:
  • Write the core Go scheduler & recovery engine (store.go + runner.go)
  • Draft the HTTP API handlers (net/http Go 1.22+ method routing)
  • Set up the Dockerfile, docker-compose.yml, and GitHub Actions CI
  Try without personalization
