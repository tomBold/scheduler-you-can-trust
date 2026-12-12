# Backend Take-Home Exercise

**A scheduler you can trust** — build a small scheduling service. Spend your time on what happens when it breaks.

Version 6

> This file is a markdown copy of the brief (`Backend Take-Home Brief v6.pdf`), kept in the repo for reference.

This task shows us how you build a backend service: which guarantees you pick, how you handle things going wrong, and how you work with AI tools. There is no single right answer. We care about your reasoning more than the number of features.

## In short

- Build a scheduling service. Callers register jobs, the service runs them on time.
- Backend only. No frontend.
- Any language. `docker compose up` must start it.
- AI tools are encouraged. Keep a prompt log and your full commit history.
- About 4 hours. Please do not spend more than 6.
- Questions: reply to the person who sent you this.

## 1. The scenario

We run work on a schedule: test suites at night, licence checks every few minutes, reports every hour. Today each service has its own timer. You will build the shared service that replaces them.

- The service will restart — deploys, crashes, a machine disappearing mid-run.
- If a job does not run, or runs twice, someone has to find out why.

Scheduling is the easy part. You will probably have it working in the first hour.

## 2. What to build

An HTTP API plus a scheduler that runs jobs when they are due. A job is a command the caller registered — a shell command, a script, or a binary available to the service. We care that it ran once, at the right time, and that you can prove it.

### Must have

- Create, list, read, pause, resume and delete schedules over HTTP. A schedule has a cron expression or interval, a command to run, a timezone, and optionally environment variables and a working directory.
- Run jobs when due. Save each run: when it was due, when it started, how long it took, the exit code, and whether it worked. Success is exit code 0; anything else is a failure.
- Run history per schedule, readable through the API, paginated, newest first.
- Schedules can be exported and imported as JSON, so a team can move them between environments.
- Survive a restart. Do not lose schedules, do not quietly run work twice.
- Pick a guarantee — at-least-once or at-most-once. Write down which, and make the code match.
- One test that kills the service mid-run and shows the guarantee still holds. If you write one test, write this one.
- `docker compose up`, README, DESIGN.md, `llm-log/`, full commit history.

### Nice to have

- Retries when a command fails, with a backoff you can explain.
- Capture the command's output and make it readable through the API.
- A `/healthz` endpoint and basic `/metrics`.
- A chaos mode that restarts the service and makes commands fail at random. Bugs it found, and you fixed, are the best thing you can show us.

### Do not build

- Any user interface.
- Running the scheduler on several machines. Assume one instance.
- Your own cron parser. Use a library.
- Hosting. We run it locally.

## 3. AI tools

Use them — ChatGPT, Claude, Copilot, Cursor, anything, including for planning. The 6 hours assume you do. We do not care if you can write a scheduler from memory. We care how you work with these tools, and where your own judgment comes in.

**Keep a prompt log.** Put your prompts in `llm-log/`, unedited. Keep the ones that failed too — they are often the most interesting. For each one, note which commit came out of it.

**Keep your full commit history.** Small commits as you go. Do not squash or rewrite before sending. We would rather see the real path than a clean one.

Everything in your repo is yours, whoever wrote it. We will ask you to explain it.

## 4. What to send

One public GitHub repository with:

- The service, with `Dockerfile` and `docker-compose.yml`.
- The tests, including the kill test, with one command to run them.
- A CI workflow that runs the tests on push.
- `README.md`: how to run it, how to run the tests, the API, and a section "What I did not finish" — what you would do next.
- `DESIGN.md` — written for whoever picks this up after you. Your guarantee and why; the decisions behind it, including two designs you dropped; and the things you assumed because we didn't say. This part carries a lot of weight.
- `llm-log/`, and one line on how long you spent.

## 5. How we review it

| What                        | What we look at                                                                                 |
| --------------------------- | ----------------------------------------------------------------------------------------------- |
| Does it hold when it breaks | Your stated guarantee is actually true. The kill test proves it, and the code matches the claim |
| Judgment                    | The decisions you made and why — in the code and in DESIGN.md                                   |
| Tests                       | Whether they go at the hard parts, not the easy ones                                            |
| Honesty                     | README and DESIGN.md describe what the code really does                                         |
| Working with AI             | What the log shows: where you pushed back on the model instead of taking the first answer       |
| Code                        | Something we could pick up and change next week                                                 |

The first two carry the most weight.

## 6. Scope

The most common mistake is building more features. A scheduler with twelve endpoints that loses a run on restart is weak. A scheduler that does the basics, says what it guarantees, and proves it with a kill test is strong.

## 7. Questions

If something is unclear, either make a sensible assumption and write it in DESIGN.md, or email and ask. Both are fine.

After we read your submission we will set up a walkthrough: you show the service, take us through DESIGN.md, and answer questions. It counts as much as the code.

Good luck.
