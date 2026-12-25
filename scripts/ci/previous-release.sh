#!/usr/bin/env bash
# Use a disposable PostgreSQL service, a shared data volume and no real credentials.
# Start the new version first, then require the published binary to read its schema.
set -euo pipefail
job="previous-${GITHUB_RUN_ID:?}-${GITHUB_RUN_ATTEMPT:?}"
volume="$job-data"
current="$job:current"
previous=ghcr.io/jasonmassie01/pg_sage:latest

cleanup() {
  docker rm -f "$job" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null
}
docker volume create "$volume" >/dev/null
trap cleanup EXIT

start() {
  local image=$1
  docker run -d --name "$job" --network host --health-interval=3s \
    -v "$volume:/var/lib/pg_sage" \
    -e SAGE_DATABASE_URL=postgres://postgres:postgres@127.0.0.1:5432/compat?sslmode=disable \
    "$image" >/dev/null
  for _ in $(seq 1 90); do
    case "$(docker inspect --format '{{.State.Health.Status}}' "$job")" in
      healthy)
        curl -fsS --max-time 10 http://127.0.0.1:8080/health >/dev/null
        curl -fsS --max-time 5 --retry 45 --retry-delay 2 --retry-max-time 90 \
          http://127.0.0.1:8080/ready >/dev/null
        docker stop "$job" >/dev/null
        docker rm "$job" >/dev/null
        return ;;
      unhealthy) break ;;
    esac
    sleep 2
  done
  echo "Version could not start on the shared schema ($image)" >&2
  return 1
}

PGPASSWORD=postgres createdb -h 127.0.0.1 -U postgres compat
docker build -t "$current" sidecar/
docker pull "$previous"
start "$current"
start "$previous"
start "$current"
