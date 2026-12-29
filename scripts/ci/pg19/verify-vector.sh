#!/usr/bin/env bash
# Use the same reversible extension test as the hosted pair for the local CLI helpers.
set -euo pipefail
[[ $# == 1 ]] || { echo 'verify-vector.sh needs a container ID or name' >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
stamp=$(docker exec "$1" psql -U postgres -d postgres -v ON_ERROR_STOP=1 -qAtX \
  -c "$(cat "$here/vector.sql")")
if ! [[ $stamp =~ ^1\.0\.0\|1\.0\.0\|off\|[0-9]+$ ]]; then
  echo "PG19 $1: expected vector 1.0.0, archive_mode off and a cluster ID, got $stamp" >&2
  exit 1
fi
printf '%s\n' "$stamp"
