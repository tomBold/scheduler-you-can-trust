# scheduler-you-can-trust

A small scheduling service. Callers register jobs over HTTP (a cron expression or an interval, plus a shell command) and the service runs them when they are due and keeps a history of every run. The brief is in [docs/TASK.md](docs/TASK.md).

**Guarantee: at-most-once.** Each due occurrence of a schedule is started at most one time. After a crash the service never re-runs anything on its own; a run it cannot account for is saved as `interrupted`, with a reason. The reasoning, the crash windows and the limits are in [DESIGN.md](DESIGN.md).

## How to run it

Requires Docker.

```sh
docker compose up --build
```

The API is then on `http://localhost:8080`. The port is published on `127.0.0.1` only, because the API runs shell commands and has no authentication. Data is kept in the `scheduler-data` volume, so it survives `docker compose down` (but not `docker compose down -v`).

A quick try:

```sh
curl -X POST localhost:8080/schedules \
  -d '{"name": "hello", "interval": "5s", "command": "echo hello"}'

curl localhost:8080/schedules
curl localhost:8080/schedules/<id>/runs
```

Without Docker (Go 1.26+, and `sh` on the PATH to run commands):

```sh
go run ./cmd/scheduler
```

### Settings

| Variable                      | Default        | Meaning                                                                       |
| ----------------------------- | -------------- | ----------------------------------------------------------------------------- |
| `SCHEDULER_ADDR`              | `:8080`        | Address the HTTP server listens on                                            |
| `SCHEDULER_DB`                | `scheduler.db` | Path of the SQLite file (`/data/scheduler.db` in the container)               |
| `SCHEDULER_GRACE`             | `1m`           | How late an occurrence may still be started; later than this it is `missed`   |
| `SCHEDULER_MAX_RUNTIME`       | `1h`           | A command running longer than this is killed and saved as `failed`            |
| `SCHEDULER_DRAIN_TIMEOUT`     | `30s`          | On SIGTERM, how long to wait for running commands before killing them         |
| `SCHEDULER_HISTORY_RETENTION` | `720h`         | Finished runs due longer ago than this are removed from the history (30 days) |
| `SCHEDULER_FAILPOINT`         | empty          | Tests only: the service exits on purpose at the named point of a run          |

`SCHEDULER_FAILPOINT` takes one of:

- `crash-after-claim`: exit after the claim is saved, before the command is launched
- `crash-after-launch`: exit after the command is launched, before its start time is saved
- `crash-before-result`: exit after the command has ended, before its result is saved

## How to run the tests

One command, in a Linux container:

```sh
docker compose run --rm --build test
```

`--build` rebuilds the test image first, so the run always uses the current code.

Or directly with Go:

```sh
go test ./...
```

On a machine without `sh` (plain Windows) the tests that run commands are skipped, so use the Docker command there.

The tests that matter most are in `test/`. They build the real binary, run it as a separate process against a temporary database, and talk to it over HTTP:

| Test file                    | What it does                                                                          |
| ---------------------------- | ------------------------------------------------------------------------------------- |
| `test/kill_test.go`          | The kill test: SIGKILL the service mid-run, restart, check nothing is started twice   |
| `test/kill_test.go`          | Crash between the claim and the launch: the command must never start                  |
| `test/kill_test.go`          | Crash between the launch and saving the start time: the command is not started again  |
| `test/kill_test.go`          | Crash between the end of the command and saving the result: it is not started again   |
| `test/scheduling_test.go`    | Results, failure, timeout, pause, overlap, missed during downtime, history trimmed    |
| `test/shutdown_unix_test.go` | SIGTERM lets a running command finish; after the drain timeout it is killed and saved |
| `test/chaos_unix_test.go`    | Chaos: random kills and stops while commands fail at random, then checks the history  |

Assertions use [testify](https://github.com/stretchr/testify).

### Chaos test

The chaos test runs three schedules that are due every second. Each command sleeps 0 to 2 seconds and exits 0 or 1, both at random. Meanwhile the test restarts the service again and again: at a random moment it either kills it (SIGKILL) or stops it (SIGTERM), and leaves it down for up to 3 seconds. At the end it checks, for every schedule:

- no run was started twice, and every command that started had a saved claim
- every due time from the first to the last has exactly one row, with no gap and no overlap
- every saved exit code is the one the command really exited with, and only exit code 0 is `succeeded`
- no run is left `running`

The normal test run does 5 restarts (about 25 seconds). To run it for longer:

```sh
docker compose run --rm -e CHAOS_RESTARTS=40 test go test -count=1 -v -timeout 0 -run Chaos ./test
```

## How to run the linter

```sh
docker compose run --rm lint
```

This runs [golangci-lint](https://golangci-lint.run) with the settings in `.golangci.yml`: the standard linters (including `go vet`), `bodyclose`, `errorlint`, and a `gofmt` formatting check. The linter version is pinned in `docker-compose.yml`.

## CI

`.github/workflows/ci.yml` runs on every push and pull request. Each job is one of the commands above, so a local run and a CI run cannot differ:

| Job          | Command                                                       | Fails when                                             |
| ------------ | ------------------------------------------------------------- | ------------------------------------------------------ |
| `lint`       | `docker compose run --rm lint`                                | The linter or the formatting check reports an issue    |
| `test`       | `docker compose run --rm --build test`                        | Any test fails                                         |
| `compose-up` | `docker compose up --build --wait`, then `curl` on `/healthz` | The service does not start, or does not become healthy |

The `compose-up` job also runs `bash --version && curl --version` with `sh -c` inside the service container, the way a command is run. It fails when the runtime image loses one of the programs the `command` field promises.

There is no deployment step: the brief says not to build hosting.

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

The response adds `id`, `next_due_at` and `created_at`. The service chooses the `id`: a create request that carries one is rejected, and import is the way to create a schedule with an id of your own. The command also gets `SCHEDULER_RUN_ID` and the service's own environment. Its output is not kept.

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
  "exit_code": 0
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

### Export and import

`GET /schedules/export` returns the schedules as an array of the objects above, each with its `id` and `paused` flag. `POST /schedules/import` takes the same array.

- Import matches by `id`: an unknown id is created, a known one is updated. A deleted schedule with that id is restored. Run history is never touched.
- Schedules that are not in the array are left alone.
- If any entry is invalid, nothing is imported.
- An id must be 1 to 64 letters, digits, `_` or `-`. The id `export` is rejected, because `GET /schedules/export` is the export endpoint.
- Importing the same array twice changes nothing the second time.
- The response is `{"created": 1, "updated": 2}`.

### Metrics

`GET /metrics` answers in the Prometheus text format, not JSON:

```text
# HELP scheduler_occurrences Due occurrences in the run history, by the status of their run.
# TYPE scheduler_occurrences gauge
scheduler_occurrences{status="running"} 1
scheduler_occurrences{status="succeeded"} 412
scheduler_occurrences{status="failed"} 3
scheduler_occurrences{status="interrupted"} 1
scheduler_occurrences{status="missed"} 7
scheduler_occurrences{status="skipped"} 0
# HELP scheduler_schedules Schedules that are not deleted, by state.
# TYPE scheduler_schedules gauge
scheduler_schedules{state="active"} 4
scheduler_schedules{state="paused"} 1
```

- `scheduler_occurrences` counts occurrences, not rows: a `missed` row that covers 7 occurrences counts as 7.
- The numbers are read from the database on every request, so they are the same after a restart.
- They cover the history that is kept (30 days by default). A number goes down when old runs are removed, so alert on a value above zero or on a rise, not on a total since start.

## Layout

| Path                  | Contents                                                                    |
| --------------------- | --------------------------------------------------------------------------- |
| `cmd/scheduler/`      | Entry point: settings, start-up order, shutdown                             |
| `internal/api/`       | HTTP handlers                                                               |
| `internal/store/`     | SQLite: schema, schedules, the dispatch transaction, run history, import    |
| `internal/scheduler/` | Next due time, what to do with a due schedule, the tick loop, boot recovery |
| `internal/executor/`  | Running one command: process group, max runtime                             |
| `test/`               | Tests against the real binary, including the kill test                      |
| `docs/TASK.md`        | The brief                                                                   |
| `DESIGN.md`           | Guarantee, decisions, dropped designs, assumptions                          |
| `llm-log/`            | Prompt log                                                                  |
| `.cursor/rules/`      | Rules the AI assistant follows in this repo                                 |

## What I did not finish

Not built, on purpose (all are nice-to-haves or outside the brief):

- Retries. A retry would be a second start of the same occurrence, which the guarantee forbids
- Command output through the API. Output is discarded
- A way to re-run an `interrupted` or `missed` run by hand
- An endpoint to edit a schedule. Use import, or delete and create
- A limit on how many commands run at the same time
- Filtering run history by status
- Sleeping until the next due time. The service polls once a second instead

Not verified:

- The GitHub Actions workflow has not run yet. The three commands it runs pass locally
- Killing the whole container mid-run (`docker compose kill -s SIGKILL`) was tried once by hand and behaved as designed. The automated kill test kills the service process only
- Loss of power. The claim relies on SQLite's `synchronous=FULL` and on the disk honouring it; no test cuts power

Known limits are listed in [DESIGN.md](DESIGN.md#known-limits).

What I would do next, in this order:

1. Automate the container-level kill test (`docker compose kill -s SIGKILL` mid-run), so the check done by hand runs in CI
2. Add a way to re-run an `interrupted` or `missed` run by hand. At-most-once leaves that decision to a person, and today the person has no tool for it
3. Keep the command's output and serve it through the API, so a failed run can be investigated without the service logs
4. Take a lock on the database file at start-up, so a second process on the same file refuses to start

## Time spent

TODO: one line on how long this took.
