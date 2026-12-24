#!/usr/bin/env bash
set -eu -o pipefail
: "${DEMO_IMAGE:?supply the locally built image}"
project="shop-proof-$$"
compose=(docker compose -f demo/compose.yml -p "$project")
cleanup() { "${compose[@]}" down -v --remove-orphans; }
trap cleanup EXIT
"${compose[@]}" up -d --wait --wait-timeout 90
curl -fsS --max-time 10 http://127.0.0.1:8080/health >/dev/null
curl -fsS --max-time 5 --retry 45 --retry-delay 2 --retry-max-time 90 \
  http://127.0.0.1:8080/ready >/dev/null
curl -fsS --max-time 10 http://127.0.0.1:8080/ | grep -qi '<html'
actual=$("${compose[@]}" exec -T shop psql -XAt -v ON_ERROR_STOP=1 -U postgres -d shop <<'SQL'
SELECT NOT rolsuper AND pg_has_role(rolname,'pg_monitor','MEMBER')
 FROM pg_roles WHERE rolname='sage_agent';
SELECT last_value > 1800000000 FROM tickets_id_seq;
SELECT NOT EXISTS(SELECT FROM pg_index WHERE indrelid='order_items'::regclass
 AND indkey[0]=2);
SELECT EXISTS(SELECT FROM pg_stat_activity WHERE usename='sage_agent' AND datname='shop');
SQL
)
[[ "$actual" == $'t\nt\nt\nt' ]] || { echo "shop fixture failed: $actual"; exit 1; }
cleanup
trap - EXIT
[[ -z "$(docker volume ls -q --filter "label=com.docker.compose.project=$project")" ]]
[[ -z "$(docker ps -aq --filter "label=com.docker.compose.project=$project")" ]]
