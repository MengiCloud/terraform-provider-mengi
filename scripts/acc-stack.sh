#!/usr/bin/env bash
# The Mengi Cloud stack the acceptance tests run against.
#
#   scripts/acc-stack.sh up <mengicloud checkout>
#   scripts/acc-stack.sh down
#
# up builds the backend from the checkout, starts it without internet access
# (scripts/acc-stack/compose.yml), seeds a user, organization and running
# cluster, creates a database fixture, starts scripts/fakeworker.py and
# writes .acc/env, which `make testacc` reads. Running up again reuses the
# stack. down stops the fake worker and removes the stack with its volumes.
#
# ACC_PROJECT (default mengi-tfacc) names the compose project, ACC_PORT
# (default 39990) is the API port, ACC_BIND (default 127.0.0.1) its address.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
acc=$repo/.acc
export ACC_PROJECT=${ACC_PROJECT:-mengi-tfacc}
export ACC_PORT=${ACC_PORT:-39990}
service_token=tfacc-dev-service-token  # gitleaks:allow (dev-only, set in scripts/acc-stack/compose.yml)
api=http://127.0.0.1:$ACC_PORT/api/v1
ready_timeout=300

compose() {
  docker compose -p "$ACC_PROJECT" --project-directory "$mengicloud" --env-file /dev/null \
    -f "$mengicloud/docker-compose.yml" -f "$repo/scripts/acc-stack/compose.yml" "$@"
}

stop_fakeworker() {
  if [ -f "$acc/fakeworker.pid" ]; then
    kill "$(cat "$acc/fakeworker.pid")" 2>/dev/null || true
    rm -f "$acc/fakeworker.pid"
  fi
}

wait_ready() {
  local deadline=$((SECONDS + ready_timeout))
  until curl -sf -o /dev/null "http://127.0.0.1:$ACC_PORT/health"; do
    if [ $SECONDS -ge $deadline ]; then
      echo "backend not ready after ${ready_timeout}s" >&2
      compose logs --no-color --tail=100 backend >&2
      exit 1
    fi
    sleep 2
  done
}

api_call() { # api_call <method> <path> [json body]
  curl -sf -X "$1" -H "Authorization: Bearer $MENGI_API_KEY" -H 'Content-Type: application/json' \
    ${3:+-d "$3"} "$api$2"
}

up() {
  mengicloud=$(cd "${1:?usage: scripts/acc-stack.sh up <mengicloud checkout>}" && pwd)
  mkdir -p "$acc"
  echo "$mengicloud" > "$acc/mengicloud"
  compose build backend
  compose up -d db redis openbao backend edge-proxy
  wait_ready

  seeded=$(compose exec -T -e PYTHONPATH=/app -w /app backend python - < "$repo/scripts/acc-stack/seed.py" | tail -1)
  field() { python3 -c 'import json,sys; print(json.loads(sys.argv[1])[sys.argv[2]])' "$seeded" "$1"; }
  export MENGI_API_KEY; MENGI_API_KEY=$(field api_key)
  cluster_id=$(field cluster_id)

  database_id=$(api_call GET "/databases?cluster_id=$cluster_id&limit=100" |
    python3 -c 'import json,sys; print(next((d["id"] for d in json.load(sys.stdin)["databases"] if d["name"] == "tfacc-db"), ""))')
  if [ -z "$database_id" ]; then
    database_id=$(api_call POST /databases "{\"cluster_id\":\"$cluster_id\",\"name\":\"tfacc-db\",\"engine\":\"postgresql\",\"engine_version\":\"17\",\"storage_size_gb\":10,\"backup_enabled\":false}" |
      python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
  fi

  cat > "$acc/env.tmp" <<EOF
MENGI_API_URL=$api
MENGI_API_KEY=$MENGI_API_KEY
MENGI_SERVICE_TOKEN=$service_token
MENGI_ACC_ORGANIZATION_ID=$(field organization_id)
MENGI_ACC_ORGANIZATION_SLUG=$(field organization_slug)
MENGI_ACC_CLUSTER_ID=$cluster_id
MENGI_ACC_CLUSTER_NAME=$(field cluster_name)
MENGI_ACC_DATABASE_ID=$database_id
EOF
  mv "$acc/env.tmp" "$acc/env"

  stop_fakeworker
  (set -a && . "$acc/env" && exec python3 -u "$repo/scripts/fakeworker.py") >> "$acc/fakeworker.log" 2>&1 &
  echo $! > "$acc/fakeworker.pid"
  echo "stack $ACC_PROJECT up at $api; environment in $acc/env, fake worker log in $acc/fakeworker.log"
}

down() {
  stop_fakeworker
  if [ -f "$acc/mengicloud" ]; then
    mengicloud=$(cat "$acc/mengicloud")
    compose down -v --remove-orphans
  else
    docker compose -p "$ACC_PROJECT" down -v --remove-orphans
  fi
  rm -rf "$acc"
}

case "${1:-}" in
  up) shift; up "$@" ;;
  down) down ;;
  *) echo "usage: scripts/acc-stack.sh up <mengicloud checkout> | down" >&2; exit 2 ;;
esac
