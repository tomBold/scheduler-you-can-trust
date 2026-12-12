# scheduler-you-can-trust

A small scheduling service: callers register jobs over HTTP and the service runs them when they are due. The brief is in [docs/TASK.md](docs/TASK.md).

## Status

**Skeleton only.** The service starts and answers `GET /healthz`. It does not store schedules or run jobs yet, and the delivery guarantee (at-least-once or at-most-once) is not chosen yet. See [What I did not finish](#what-i-did-not-finish).

## How to run it

Requires Docker.

```sh
docker compose up --build
curl http://localhost:8080/healthz
```

Without Docker (Go 1.26+):

```sh
go run ./cmd/scheduler
```

| Variable         | Default | Meaning                            |
| ---------------- | ------- | ---------------------------------- |
| `SCHEDULER_ADDR` | `:8080` | Address the HTTP server listens on |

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

The tests in `test/` build the real binary and run it as a separate process. Assertions use [testify](https://github.com/stretchr/testify).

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

There is no deployment step: the brief says not to build hosting.

## API

| Method and path | Status      | Description                         |
| --------------- | ----------- | ----------------------------------- |
| `GET /healthz`  | Implemented | Returns `200` and `{"status":"ok"}` |

Everything else the brief asks for (schedules, run history, export and import) is not implemented yet.

## Layout

| Path                  | Contents                                                  |
| --------------------- | --------------------------------------------------------- |
| `cmd/scheduler/`      | Entry point: HTTP server and graceful shutdown            |
| `internal/api/`       | HTTP handlers                                             |
| `internal/store/`     | Persistence (empty)                                       |
| `internal/scheduler/` | Due-time loop and restart recovery (empty)                |
| `internal/executor/`  | Running a job's command (empty)                           |
| `test/`               | Tests against the real binary; the kill test will go here |
| `docs/TASK.md`        | The brief                                                 |
| `DESIGN.md`           | Guarantee, decisions, dropped designs, assumptions        |
| `llm-log/`            | Prompt log                                                |
| `.cursor/rules/`      | Rules the AI assistant follows in this repo               |

## What I did not finish

Everything except the skeleton:

- Delivery guarantee: not chosen, so `DESIGN.md` is still an outline
- Schedules: create, list, read, pause, resume, delete
- Running jobs when due and saving each run
- Run history per schedule, paginated, newest first
- Export and import as JSON
- Surviving a restart without losing schedules or quietly running work twice
- The kill test (only the harness it will use exists)
- Nice-to-haves: retries, command output through the API, `/metrics`, chaos mode

## Time spent

TODO: one line on how long this took.
