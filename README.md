# scheduler-you-can-trust

A small scheduling service. Callers register jobs over HTTP: a cron expression or an interval, plus a shell command. The service runs them when they are due and keeps a history of every run. The brief is in [docs/TASK.md](docs/TASK.md).

**Guarantee: at-most-once.** Each due occurrence of a schedule is started at most one time.

## The guarantee

A schedule that is due every hour has one occurrence per hour. For each occurrence the service starts the command once or not at all. It never starts it twice, also not after a crash.

Why this one and not at-least-once: a command is any shell command. The service cannot know whether running it twice is harmless (a report) or not (an email, a payment), so it never decides that on its own.

How the code keeps it:

1. **Claim first.** Before a command is started, a row for that occurrence is saved to disk with status `running`. The database allows only one row per schedule and due time.
2. **Then launch.** A command is started only from a claim that was saved.
3. **Never re-run after a restart.** At start-up every row still `running` becomes `interrupted`. Nothing is started again.

The life of one occurrence, and the status it ends in:

```mermaid
flowchart TD
    due(["An occurrence is due"])
    claim["1. Claim saved to disk<br/>status: running"]
    launch["2. Command launched"]
    missed["missed<br/>never started"]
    skipped["skipped<br/>never started"]
    succeeded["succeeded"]
    failed["failed"]
    interrupted["interrupted<br/>set at the next start,<br/>never started again"]

    due -- "found too late, or a later<br/>occurrence is already due" --> missed
    due -- "previous run of the same<br/>schedule is still running" --> skipped
    due --> claim
    claim --> launch
    launch -- "exit code 0" --> succeeded
    launch -- "other exit code,<br/>could not start, or killed" --> failed
    claim -. "3. service stops<br/>any time after the claim" .-> interrupted
```

`DESIGN.md` has the same flow in more detail, and the state diagrams of a run and of a schedule.

What it costs: an occurrence can end up not run, or cut off part-way. That is never silent. The run history shows it, with a reason, and the service log has a warning:

- `interrupted`: the service stopped while the run was claimed. Whether the command finished is unknown.
- `missed`: the occurrence was found too late to start, for example after downtime.
- `skipped`: the previous run of the same schedule was still running.

Running such an occurrence again is a decision for a person. The reasoning in full, every crash window and the limits are in [DESIGN.md](DESIGN.md).

## How to run it

Requires Docker.

```sh
docker compose up --build
```

The API is then on `http://localhost:8080`. A quick try:

```sh
curl -X POST localhost:8080/schedules \
  -d '{"name": "hello", "interval": "5s", "command": "echo hello"}'

curl localhost:8080/schedules
curl localhost:8080/schedules/<id>/runs
```

- The port is published on `127.0.0.1` only, because the API runs shell commands and has no authentication.
- Data is kept in the `scheduler-data` volume, so it survives `docker compose down` (but not `docker compose down -v`).
- Without Docker: `go run ./cmd/scheduler`. This needs Go 1.26+, and `sh` on the PATH to run commands.

## How to run the tests

One command, in a Linux container:

```sh
docker compose run --rm --build test
```

`go test ./...` also works. On a machine without `sh` (plain Windows) it skips the tests that run commands, so use the Docker command there.

The tests that matter most are in `test/`. They build the real binary, run it as a separate process against a temporary database, and talk to it over HTTP:

| Test file                    | What it does                                                                          |
| ---------------------------- | ------------------------------------------------------------------------------------- |
| `test/kill_test.go`          | The kill test: SIGKILL the service mid-run, restart, check nothing is started twice   |
| `test/kill_test.go`          | Crash at three points of a run (failpoints): the run is never started a second time   |
| `test/scheduling_test.go`    | Results, output, failure, timeout, pause, overlap, missed in downtime, history trim   |
| `test/shutdown_unix_test.go` | SIGTERM lets a running command finish; after the drain timeout it is killed and saved |
| `test/chaos_unix_test.go`    | Chaos: random kills and stops while commands fail at random, then checks the history  |

What each test proves, and what it does not, is in [DESIGN.md](DESIGN.md) under "What the tests prove, and what they do not".

The chaos test does 5 restarts in a normal run (about 25 seconds). To run it for longer:

```sh
docker compose run --rm -e CHAOS_RESTARTS=40 test go test -count=1 -v -timeout 0 -run Chaos ./test
```

## Linter and CI

```sh
docker compose run --rm lint
```

This runs [golangci-lint](https://golangci-lint.run) with the settings in `.golangci.yml`.

`.github/workflows/ci.yml` runs on every push and pull request, as three jobs:

- `lint`: the linter command above.
- `test`: the test command above.
- `compose-up`: `docker compose up --build --wait`, then a request to `/healthz`, then `bash --version && curl --version` inside the service container.

## API

JSON in, JSON out. Times are UTC in RFC 3339 format. An error is `{"error": "..."}` with status `400` (bad input), `404` (unknown schedule) or `500`. Unknown fields in a request body are rejected.

| Method and path               | Success | Description                                               |
| ----------------------------- | ------- | --------------------------------------------------------- |
| `POST /schedules`             | `201`   | Create a schedule                                         |
| `GET /schedules`              | `200`   | List schedules (not the deleted ones)                     |
| `GET /schedules/{id}`         | `200`   | Read one schedule                                         |
| `DELETE /schedules/{id}`      | `204`   | Delete a schedule; its run history stays readable         |
| `POST /schedules/{id}/pause`  | `200`   | Stop dispatching the schedule; a run in progress finishes |
| `POST /schedules/{id}/resume` | `200`   | Dispatch again, starting from the next due time after now |
| `GET /schedules/{id}/runs`    | `200`   | Run history, newest first, paginated                      |
| `GET /schedules/export`       | `200`   | All schedules as a JSON array                             |
| `POST /schedules/import`      | `200`   | Create or update schedules from that array                |
| `GET /healthz`                | `200`   | `{"status":"ok"}`                                         |
| `GET /metrics`                | `200`   | Counts per run status and schedule state, as plain text   |

### Schedule

```json
{
  "name": "nightly report",
  "cron": "30 2 * * *",
  "timezone": "Europe/Berlin",
  "command": "echo report for $REGION >> report.log",
  "env": {"REGION": "eu"},
  "workdir": "/tmp"
}
```

| Field      | Required     | Meaning                                                                                       |
| ---------- | ------------ | --------------------------------------------------------------------------------------------- |
| `command`  | yes          | Run with `sh -c`. The image has the BusyBox tools, `bash` and `curl`, nothing else            |
| `cron`     | one of these | Five-field cron expression, evaluated in `timezone`; no `@hourly` or `@every` shortcuts       |
| `interval` | one of these | A duration such as `30s`, `5m` or `1h`; at least `1s`. First run is one interval after create |
| `timezone` | no           | IANA name; default `UTC`                                                                      |
| `name`     | no           | Free text                                                                                     |
| `env`      | no           | Extra environment variables for the command                                                   |
| `workdir`  | no           | Working directory for the command                                                             |
| `paused`   | no           | `true` creates the schedule paused                                                            |

The response adds `id`, `next_due_at` and `created_at`. The service chooses the `id`: a create request that carries one is rejected, and import is the way to create a schedule with an id of your own. The command also gets `SCHEDULER_RUN_ID` and the service's own environment.

### Run history

`GET /schedules/{id}/runs?limit=50&cursor=...` returns `{"runs": [...], "next_cursor": "..."}`. `limit` is 1 to 200 (default 50). Pass `next_cursor` back as `cursor` for the next, older page; it is `null` on the last page.

```json
{
  "id": 12,
  "schedule_id": "42fddfea963ef29ceffae58b4623623e",
  "due_at": "2026-12-12T02:18:16.962Z",
  "last_due_at": null,
  "occurrence_count": 1,
  "status": "succeeded",
  "reason": "",
  "command": "echo report for $REGION >> report.log",
  "claimed_at": "2026-12-12T02:18:17.250Z",
  "started_at": "2026-12-12T02:18:17.252Z",
  "finished_at": "2026-12-12T02:18:19.300Z",
  "duration_ms": 2048,
  "exit_code": 0,
  "output": "",
  "output_truncated": false
}
```

| Status        | Meaning                                                                                                    |
| ------------- | ---------------------------------------------------------------------------------------------------------- |
| `running`     | Claimed; the command is running or about to start                                                          |
| `succeeded`   | Exit code 0                                                                                                |
| `failed`      | Non-zero exit code, could not start, killed after the max runtime, or killed at shutdown; see `reason`     |
| `interrupted` | The service stopped while this run was claimed. The outcome is unknown and the run is never started again  |
| `missed`      | Never started: it was more than the grace period late, or a later occurrence was already due; see `reason` |
| `skipped`     | Never started, because the previous run of the same schedule was still running                             |

A field is `null` when it is unknown or does not apply (for example `exit_code` of an `interrupted` run). A `missed` or `skipped` row can cover several occurrences in a row: `occurrence_count` of them, from `due_at` to `last_due_at`.

`output` is what the command printed, standard output and standard error together, in the order they were written:

- It is saved when the run finishes, so only `succeeded` and `failed` runs have it. A `running` or `interrupted` run has `""`.
- Only the last 16 KiB are kept. `output_truncated` is `true` when the beginning was dropped.
- Anyone who can call the API can read it, so a command should not print secrets.

### Export and import

`GET /schedules/export` returns the schedules as an array of the objects above, each with its `id` and `paused` flag. `POST /schedules/import` takes the same array and answers `{"created": 1, "updated": 2}`.

- Import matches by `id`: an unknown id is created, a known one is updated, a deleted one is restored.
- Run history is never touched, and schedules that are not in the array are left alone.
- If any entry is invalid, nothing is imported.
- Importing the same array twice changes nothing the second time.
- An id must be 1 to 64 letters, digits, `_` or `-`, and it cannot be `export`.

### Metrics

`GET /metrics` answers in the Prometheus text format, not JSON. It has two gauges, for example:

```text
scheduler_occurrences{status="missed"} 7
scheduler_schedules{state="active"} 4
```

- `scheduler_occurrences` has one line per run status. It counts occurrences, not rows: a `missed` row that covers 7 occurrences counts as 7.
- `scheduler_schedules` has one line for `active` and one for `paused`.
- The numbers are read from the database on every request, so they are the same after a restart.
- They cover the history that is kept (30 days by default). A number goes down when old runs are removed, so alert on a value above zero or on a rise, not on a total since start.

## Settings

Environment variables of the service:

| Variable                      | Default        | Meaning                                                                       |
| ----------------------------- | -------------- | ----------------------------------------------------------------------------- |
| `SCHEDULER_ADDR`              | `:8080`        | Address the HTTP server listens on                                            |
| `SCHEDULER_DB`                | `scheduler.db` | Path of the SQLite file (`/data/scheduler.db` in the container)               |
| `SCHEDULER_GRACE`             | `1m`           | How late an occurrence may still be started; later than this it is `missed`   |
| `SCHEDULER_MAX_RUNTIME`       | `1h`           | A command running longer than this is killed and saved as `failed`            |
| `SCHEDULER_DRAIN_TIMEOUT`     | `30s`          | On SIGTERM, how long to wait for running commands before killing them         |
| `SCHEDULER_HISTORY_RETENTION` | `720h`         | Finished runs due longer ago than this are removed from the history (30 days) |
| `SCHEDULER_FAILPOINT`         | empty          | Tests only: the service exits on purpose at the named point of a run          |

`SCHEDULER_FAILPOINT` is `crash-after-claim`, `crash-after-launch` or `crash-before-result`. The tests in `test/kill_test.go` use them.

## Nice-to-haves from the brief

| Nice-to-have in the brief      | Status          | Where, or why not                                                             |
| ------------------------------ | --------------- | ----------------------------------------------------------------------------- |
| Retries with a backoff         | Not built       | A retry is a second start of the same occurrence, which the guarantee forbids |
| Command output through the API | Built           | The `output` field of every run in the run history                            |
| `/healthz` and `/metrics`      | Built           | `GET /healthz` and `GET /metrics`, both in the API section                    |
| Chaos mode                     | Built as a test | `test/chaos_unix_test.go`, in every test run. It has not found a bug so far   |

## What I did not finish

Not built, on purpose (all are nice-to-haves or outside the brief):

- Retries. A retry would be a second start of the same occurrence, which the guarantee forbids
- Output of an `interrupted` run. Output is saved with the result, and an interrupted run has no result
- A way to re-run an `interrupted` or `missed` run by hand
- An endpoint to edit a schedule. Use import, or delete and create
- A limit on how many commands run at the same time
- Filtering run history by status
- Sleeping until the next due time. The service polls once a second instead

Not verified:

- Killing the whole container mid-run (`docker compose kill -s SIGKILL`) was tried by hand only, and behaved as designed. The automated kill test kills the service process, which is what the brief asks for
- Loss of power. The claim relies on SQLite's `synchronous=FULL` and on the disk honouring it; no test cuts power

Known limits are listed in the last section of [DESIGN.md](DESIGN.md).

What I would do next, in this order:

1. Automate the container-level kill test (`docker compose kill -s SIGKILL` mid-run), so the check done by hand runs in CI
2. Add a way to re-run an `interrupted` or `missed` run by hand. At-most-once leaves that decision to a person, and today the person has no tool for it
3. Write the command's output to disk while it runs, so an `interrupted` run keeps what it printed before the service stopped
4. Take a lock on the database file at start-up, so a second process on the same file refuses to start

## Layout

The service, one file per line. Each `internal/` directory also holds the unit tests of its files (`*_test.go`).

| Path                                   | Contents                                                                                        |
| -------------------------------------- | ----------------------------------------------------------------------------------------------- |
| `cmd/scheduler/main.go`                | Entry point: reads the settings, starts recovery, the scheduler and the HTTP server, shuts down |
| `internal/api/api.go`                  | The routes, JSON responses and error responses                                                  |
| `internal/api/schedules.go`            | Create, list, read, delete, pause and resume a schedule                                         |
| `internal/api/runs.go`                 | Run history of a schedule, with paging                                                          |
| `internal/api/transfer.go`             | Export and import, with the checks on an imported schedule                                      |
| `internal/api/metrics.go`              | `/metrics` in the Prometheus text format                                                        |
| `internal/store/store.go`              | Opens the SQLite file and holds the schema of both tables                                       |
| `internal/store/schedules.go`          | Reads and writes the `schedules` table                                                          |
| `internal/store/runs.go`               | The `runs` table: the claim transaction, start, result, recovery, history, trimming             |
| `internal/store/import.go`             | The export query and the import, which creates or updates by id                                 |
| `internal/store/metrics.go`            | The counts behind `/metrics`                                                                    |
| `internal/scheduler/scheduler.go`      | The tick loop, launch of a claimed run, recovery at start, drain at shutdown, failpoints        |
| `internal/scheduler/plan.go`           | Decides what happens to a due schedule: start it, or record `missed` or `skipped`               |
| `internal/scheduler/timing.go`         | Validates a schedule and computes its next due time, using the cron library                     |
| `internal/executor/executor.go`        | Runs one command: env, workdir, output, max runtime                                             |
| `internal/executor/procgroup_unix.go`  | Kills a command together with the processes it started (Linux, macOS)                           |
| `internal/executor/procgroup_other.go` | Stand-in for the file above, so the code compiles on Windows                                    |

Tests against the real binary, and everything around the code:

| Path                         | Contents                                                                            |
| ---------------------------- | ----------------------------------------------------------------------------------- |
| `test/harness_test.go`       | Builds the binary, starts and stops the service, HTTP helpers for the tests         |
| `test/kill_test.go`          | The kill test and the three failpoint crash tests                                   |
| `test/scheduling_test.go`    | Results, output, failure, timeout, pause, overlap, missed in downtime, history trim |
| `test/shutdown_unix_test.go` | Graceful stop on SIGTERM, and the kill after the drain timeout                      |
| `test/chaos_unix_test.go`    | The chaos test                                                                      |
| `test/smoke_test.go`         | The service starts, and starts again on the same database after a kill              |
| `Dockerfile`                 | Builds the service image and the test image                                         |
| `docker-compose.yml`         | The `scheduler` service with its volume, and the `test` and `lint` commands         |
| `.github/workflows/ci.yml`   | CI: lint, tests, and a `docker compose up` check                                    |
| `.golangci.yml`              | Linter settings                                                                     |
| `docs/TASK.md`               | The brief                                                                           |
| `DESIGN.md`                  | The guarantee, the decisions, dropped designs, assumptions, known limits            |
| `llm-log/`                   | Prompt log                                                                          |
| `.cursor/rules/`             | Rules the AI assistant follows in this repo                                         |

## Time spent

TODO: one line on how long this took.
