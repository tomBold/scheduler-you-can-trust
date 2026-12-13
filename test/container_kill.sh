#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

project="containerkill$$"
override="$root/.container-kill-${project}.yml"
down_seconds=20

cleanup() {
  docker compose -p "$project" -f docker-compose.yml -f "$override" down -v >/dev/null 2>&1 || true
  rm -f "$override"
}
trap cleanup EXIT

cat > "$override" <<'EOF'
services:
  scheduler:
    restart: "no"
EOF

compose() {
  docker compose -p "$project" -f docker-compose.yml -f "$override" "$@"
}

read_marker() {
  # Git Bash rewrites arguments that start with / before docker.exe sees them.
  MSYS2_ARG_CONV_EXCL='/data' compose exec -T scheduler cat /data/marker.txt 2>/dev/null | tr -d '\r' || true
}

compose up --build -d --wait

schedule_json=$(curl -fsS -X POST http://127.0.0.1:8080/schedules \
  -H 'Content-Type: application/json' \
  -d '{"name":"container kill","interval":"1s","command":"echo start:$SCHEDULER_RUN_ID >> /data/marker.txt; sleep 15; echo end:$SCHEDULER_RUN_ID >> /data/marker.txt"}')
schedule_id=$(printf '%s' "$schedule_json" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
if [ -z "$schedule_id" ]; then
  echo "create schedule failed: $schedule_json" >&2
  exit 1
fi

run_id=
marker=
for ((i = 0; i < 40; i++)); do
  marker=$(read_marker)
  run_id=$(printf '%s\n' "$marker" | sed -n 's/^start:\([0-9][0-9]*\)$/\1/p' | head -n 1)
  if [ -n "$run_id" ]; then
    break
  fi
  sleep 0.5
done
if [ -z "$run_id" ]; then
  echo "no start marker before the kill" >&2
  printf '%s\n' "$marker" >&2
  compose logs
  exit 1
fi
starts_before=$(printf '%s\n' "$marker" | grep -c '^start:' || true)
if [ "$starts_before" -ne 1 ]; then
  echo "expected one start marker before the kill, got $starts_before" >&2
  printf '%s\n' "$marker" >&2
  exit 1
fi

compose kill -s SIGKILL scheduler
sleep "$down_seconds"

running=$(docker inspect -f '{{.State.Running}}' "${project}-scheduler-1" 2>/dev/null || echo missing)
if [ "$running" != "false" ]; then
  echo "scheduler did not stay down after SIGKILL (running=$running)" >&2
  exit 1
fi

compose up -d --wait

run_record() {
  printf '%s' "$1" | tr '{' '\n' | grep -F "\"id\":${2}," || true
}

record_status() {
  printf '%s' "$1" | sed -n 's/.*"status":"\([^"]*\)".*/\1/p'
}

later_ok=0
for ((i = 0; i < 90; i++)); do
  runs=$(curl -fsS "http://127.0.0.1:8080/schedules/${schedule_id}/runs?limit=50")
  record=$(run_record "$runs" "$run_id")
  status=$(record_status "$record")
  later=$(printf '%s' "$runs" | tr '{' '\n' | grep '"status":"succeeded"' | grep -v -F "\"id\":${run_id}," || true)
  if [ "$status" = "interrupted" ] && [ -n "$later" ]; then
    later_ok=1
    break
  fi
  sleep 1
done
if [ "$later_ok" -ne 1 ]; then
  echo "the killed run was not interrupted, or no later run succeeded" >&2
  curl -fsS "http://127.0.0.1:8080/schedules/${schedule_id}/runs?limit=50" >&2 || true
  exit 1
fi

marker=$(read_marker)
starts=$(printf '%s\n' "$marker" | grep -c "^start:${run_id}$" || true)
ends=$(printf '%s\n' "$marker" | grep -c "^end:${run_id}$" || true)
later_ends=$(printf '%s\n' "$marker" | grep -c '^end:' || true)
if [ "$starts" -ne 1 ] || [ "$ends" -ne 0 ] || [ "$later_ends" -lt 1 ]; then
  echo "marker for killed run $run_id: starts=$starts ends=$ends later_ends=$later_ends" >&2
  printf '%s\n' "$marker" >&2
  exit 1
fi

echo "container kill test passed: run $run_id is interrupted, started once, and wrote no end line"
