# scheduler-you-can-trust

A small scheduling service. Callers register jobs over HTTP: a cron expression or an interval, plus a shell command. The service runs them when they are due and keeps a history of every run. The brief is in [docs/TASK.md](docs/TASK.md).

**Guarantee: at-most-once.** Each due occurrence is started at most once, also after a crash. A command is any shell command, so the service never decides that running it twice is safe. An occurrence that did not run, or was cut off, is saved with a reason (`interrupted`, `missed`, or `skipped`). The reasoning, the crash windows, and the limits are in [DESIGN.md](DESIGN.md).

## How to run it

Requires Docker.

```sh
docker compose up --build
```

The API is then on `http://localhost:8080`.

```sh
curl -X POST localhost:8080/schedules \
  -d '{"name": "hello", "interval": "5s", "command": "echo hello"}'

curl localhost:8080/schedules
curl localhost:8080/schedules/<id>
curl localhost:8080/schedules/<id>/runs
curl -X POST localhost:8080/schedules/<id>/pause
curl -X POST localhost:8080/schedules/<id>/resume
curl localhost:8080/schedules/export
curl localhost:8080/healthz
curl localhost:8080/metrics
```

The port is published on `127.0.0.1` only: the API runs shell commands and has no authentication. Data is the `scheduler-data` volume. It survives `docker compose down`, and `docker compose down -v` deletes it.

Without Docker: `go run ./cmd/scheduler`. It listens on `127.0.0.1:8080` and needs Go 1.26+ and `sh` on the PATH. `SCHEDULER_ADDR` changes the listen address.

### Viewing the database

With the service running, open it read-only in [SQLite Web](https://github.com/coleifer/sqlite-web) on `http://localhost:8081`. Run it from the project folder; the same command works on Windows (PowerShell), macOS and Linux:

```sh
docker run --rm -d --name sqlite-viewer --volumes-from "$(docker compose ps -q scheduler):ro" -p 127.0.0.1:8081:8080 ghcr.io/coleifer/sqlite-web:latest scheduler.db --read-only
```

Stop it:

```sh
docker stop sqlite-viewer
```

## How to run the tests

```sh
docker compose run --rm --build test
```

That prints one line per test and a `DONE` line with how many ran. The service log is printed only when a test fails. `go test ./...` skips the tests that run commands when `sh` is not on the PATH, and on Windows it does not compile the Linux-only tests, so the Docker command is the full suite.

The kill test the brief asks for is in that run: `test/kill_test.go` sends SIGKILL to the service process mid-run, restarts it, and checks the occurrence is not started twice.

`test/container_kill.sh` is not part of that command. It kills the whole container, so it runs on the machine. CI runs it. Locally, with Docker up and `127.0.0.1:8080` free:

```sh
bash test/container_kill.sh
```

The chaos test is in the suite (5 restarts). For a longer one:

```sh
docker compose run --rm -e CHAOS_RESTARTS=40 test gotestsum --format testname -- -count=1 -timeout 0 -run Chaos ./test
```

Lint: `docker compose run --rm lint`.

CI runs on every push and every pull request: lint, the tests (a failure is marked on the job, and the run uploads `junit.xml` as `test-report`), `docker compose up` with a check of `/healthz`, and the container kill.

## API

JSON in, JSON out. Times are UTC in RFC 3339. An error is `{"error": "..."}` with status `400` (bad input), `404` (unknown schedule), or `500`. Unknown fields in a request body are rejected.

| Method and path               | Success | What it does                                      |
| ----------------------------- | ------- | ------------------------------------------------- |
| `POST /schedules`             | `201`   | Create a schedule                                 |
| `GET /schedules`              | `200`   | List schedules that are not deleted               |
| `GET /schedules/{id}`         | `200`   | Read one schedule                                 |
| `DELETE /schedules/{id}`      | `204`   | Delete a schedule; its run history stays readable |
| `POST /schedules/{id}/pause`  | `200`   | Stop dispatching; a run in progress finishes      |
| `POST /schedules/{id}/resume` | `200`   | Dispatch again, from the next due time after now  |
| `GET /schedules/{id}/runs`    | `200`   | Run history, newest first                         |
| `GET /schedules/export`       | `200`   | All schedules as a JSON array                     |
| `POST /schedules/import`      | `200`   | Create or update schedules from that array        |
| `GET /healthz`                | `200`   | `{"status":"ok"}`                                 |
| `GET /metrics`                | `200`   | Counts, as Prometheus text                        |

### Creating a schedule

```json
{
  "name": "nightly report",
  "cron": "30 2 * * *",
  "timezone": "Europe/Berlin",
  "command": "echo report for $REGION >> report.log",
  "env": { "REGION": "eu" },
  "workdir": "/tmp"
}
```

`command` is required and runs with `sh -c`. The image has the BusyBox tools, `bash`, and `curl`. Give either `cron` (five fields, in `timezone`; no `@hourly` or `@every`) or `interval` (a duration of at least `1s`, such as `30s` or `1h`). `timezone` defaults to `UTC`. `name`, `env`, and `workdir` are optional. `paused: true` creates it paused. An interval schedule is first due one interval after it is created.

The response adds `id`, `next_due_at`, and `created_at`. The service chooses the id. A create that sends one is rejected; import is how to set an id. The command also gets `SCHEDULER_RUN_ID` and the service's own environment.

### Run history

`GET /schedules/{id}/runs?limit=50&cursor=...` returns `{"runs": [...], "next_cursor": "..."}`. `limit` is 1 to 200, default 50. Pass `next_cursor` back as `cursor` for the next, older page. It is `null` on the last page.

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

| Status        | Meaning                                                                                   |
| ------------- | ----------------------------------------------------------------------------------------- |
| `running`     | Claimed; the command is running or about to start                                         |
| `succeeded`   | Exit code 0                                                                               |
| `failed`      | Non-zero exit, could not start, or killed at the max runtime or at shutdown; see `reason` |
| `interrupted` | The service stopped while this run was claimed. Never started again                       |
| `missed`      | Never started: a later occurrence was already due                                         |
| `skipped`     | Never started: the previous run of this schedule was still running                        |

A field is `null` when it does not apply. A `missed` or `skipped` row can cover several occurrences: `occurrence_count` of them, from `due_at` to `last_due_at`.

`output` is stdout and stderr together, saved when the run finishes, so only `succeeded` and `failed` have it. Only the last 16 KiB are kept; `output_truncated` is `true` when the start was dropped. Anyone who can call the API can read it.

### Export, import, metrics

`GET /schedules/export` returns the schedules, each with its `id` and `paused` flag. `POST /schedules/import` takes that array and answers `{"created": 1, "updated": 2}`. It matches by `id`: unknown ids are created, known ones updated, deleted ones restored. Run history is kept, and schedules missing from the array are left alone. One invalid entry imports nothing. Importing the same array twice changes nothing the second time. An id is 1 to 64 letters, digits, `_` or `-`, and it cannot be `export`.

`GET /metrics` is Prometheus text, read from the database on each request. `scheduler_occurrences` counts occurrences per status (a `missed` row of 7 counts as 7). `scheduler_schedules` counts `active` and `paused`.

## Settings

| Variable                  | Default          | Meaning                                                               |
| ------------------------- | ---------------- | --------------------------------------------------------------------- |
| `SCHEDULER_ADDR`          | `127.0.0.1:8080` | Listen address. The image sets `:8080`                                |
| `SCHEDULER_DB`            | `scheduler.db`   | SQLite file. `/data/scheduler.db` in the container                    |
| `SCHEDULER_MAX_RUNTIME`   | `1h`             | Longer than this, the command is killed and saved as `failed`         |
| `SCHEDULER_DRAIN_TIMEOUT` | `30s`            | On SIGTERM, how long to wait for running commands before killing them |

## What I did not finish

Not built, on purpose:

- Retries. A retry is a second start of the same occurrence, which the guarantee forbids
- Output of an `interrupted` run. Output is saved with the result, and an interrupted run has no result
- A way to re-run an `interrupted` or `missed` run by hand
- An endpoint to edit a schedule. Import, or delete and create
- A limit on how many commands run at once
- Filtering run history by status
- Sleeping until the next due time. The service polls once a second

Of the brief's nice-to-haves, command output, `/healthz`, `/metrics`, and the chaos test are built. Retries are not, for the reason above. The chaos test is `test/chaos_unix_test.go` and runs with the suite. It has not found a bug so far.

Not verified: loss of power. The claim relies on SQLite's `synchronous=FULL` and on the disk honouring it. Known limits are the last section of [DESIGN.md](DESIGN.md).

What I would do next, in this order:

1. A way to re-run an `interrupted` or `missed` run by hand. At-most-once leaves that to a person, and there is no tool for it
2. Write the command's output to disk while it runs, so an `interrupted` run keeps what it printed
3. Take a lock on the database file at start-up, so a second process on the same file refuses to start

## Time spent

~4-5 hours
