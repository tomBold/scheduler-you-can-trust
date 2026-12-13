#!/bin/sh
set -eu

if [ "$#" -eq 0 ]; then
  set -- -count=1 -v ./...
fi

red=$(printf '\033[31m')
off=$(printf '\033[0m')
log=$(mktemp)

set +e
set -o pipefail
go test "$@" 2>&1 | tee "$log" | while IFS= read -r line; do
  case "$line" in
    *'--- FAIL:'*|FAIL*|*'"level":"ERROR"'*)
      printf '%s%s%s\n' "$red" "$line" "$off"
      ;;
    *)
      printf '%s\n' "$line"
      ;;
  esac
done
status=$?
set -e

failed=$(grep -c -- '--- FAIL:' "$log" || true)
rm -f "$log"

if [ "$failed" -gt 0 ]; then
  printf '%s%d tests failed%s\n' "$red" "$failed" "$off" >&2
else
  printf '0 tests failed\n' >&2
fi

exit "$status"
