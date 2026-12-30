#!/usr/bin/env bash
# Self-contained end-to-end runner: spins up an ephemeral PostgreSQL, boots the API
# (which auto-migrates + seeds), runs the fetch-based E2E test, then tears everything down.
#
# Usage:   ./test/e2e/run-local.sh [test ...]
#          Runs the given test files of test/e2e (default: api-e2e.mjs). uploads-e2e.mjs
#          needs S3_ENDPOINT, S3_ACCESS_KEY, and S3_SECRET_KEY of a store with a bucket;
#          nomail-e2e.mjs needs MAIL_PROVIDER=none; smtp-e2e.mjs needs MAIL_PROVIDER=smtp
#          with the SMTP_* settings and MAIL_FROM of a Mailpit (see the file).
# Needs:   go, node (18+), and PostgreSQL server binaries (initdb/postgres/psql) installed.
# Nothing is left behind: the temp cluster lives in a mktemp dir removed on exit.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$REPO_ROOT"
# start_postgres and stop_postgres
source "$REPO_ROOT/test/postgres.sh"

command -v go   >/dev/null || { echo "ERROR: go not found";   exit 1; }
command -v node >/dev/null || { echo "ERROR: node not found"; exit 1; }

# --- config (override via env) ---
PGPORT="${PGPORT:-55432}"
APP_PORT="${APP_PORT:-8080}"
DB_NAME="${DB_NAME:-template_backend}"
DB_USER="${DB_USER:-postgres}"

WORKDIR="$(mktemp -d)"
APP_BIN="$WORKDIR/api"
APP_PID=""

cleanup() {
  set +e
  [ -n "$APP_PID" ] && kill "$APP_PID" 2>/dev/null
  stop_postgres
  wait 2>/dev/null
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

start_postgres

# --- env consumed by cmd/api and by api-e2e.mjs (promote step) ---
export DB_HOST=127.0.0.1 DB_PORT="$PGPORT" DB_USER="$DB_USER" DB_PASSWORD="${DB_PASSWORD:-postgres}"
export DB_NAME="$DB_NAME" DB_SSL_MODE=disable DB_TIME_ZONE=UTC
export CACHE_PROVIDER=memory SECRET_KEY="${SECRET_KEY:-e2e-only-secret-key-not-for-production-use}"
# The test creates its own users through the public register endpoint.
export AUTH_ALLOW_REGISTER=true
# The test talks to the app from 127.0.0.1 and gives each section its own client IP
# via X-Forwarded-For, so the 10/min auth rate limit is per section.
export TRUSTED_PROXY_HEADER=X-Forwarded-For TRUSTED_PROXIES=127.0.0.1
# Realtime stays off even if a developer's .env enables it (godotenv does not
# override variables that are already set, even empty ones): the test expects 503.
export CENTRIFUGO_API_KEY= CENTRIFUGO_TOKEN_HMAC_SECRET_KEY=
# Emails go to the app log instead of being sent (the log sender needs
# APP_ENV=development); the test reads the verification and reset links from APP_LOG.
# A MAIL_PROVIDER set by the caller wins, such as none for nomail-e2e.mjs or smtp
# for smtp-e2e.mjs (with the caller's SMTP_* settings and MAIL_FROM).
export APP_ENV=development MAIL_PROVIDER="${MAIL_PROVIDER:-log}" FRONTEND_URL=http://localhost:5173
export APP_LOG="$WORKDIR/app.log"
export BIND_ADDRESS=127.0.0.1 BIND_PORT="$APP_PORT"
export BASE_URL="http://127.0.0.1:$APP_PORT"
export PSQL="$PGBIN/psql"

echo "==> build app"
go build -o "$APP_BIN" ./cmd/api

echo "==> run app (auto-migrate + seed) on $BASE_URL"
"$APP_BIN" > "$APP_LOG" 2>&1 &
APP_PID=$!
for i in $(seq 1 60); do
  node -e "fetch('$BASE_URL/health').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))" >/dev/null 2>&1 && break
  kill -0 "$APP_PID" 2>/dev/null || { echo "ERROR: app exited early"; cat "$WORKDIR/app.log"; exit 1; }
  sleep 0.5
  [ "$i" -eq 60 ] && { echo "ERROR: app health never came up"; cat "$WORKDIR/app.log"; exit 1; }
done
echo "    health OK"

echo "==> migration status"
go run ./cmd/migration status 2>&1 || true

RC=0
for test in "${@:-api-e2e.mjs}"; do
  echo "==> run $test"
  node "$SCRIPT_DIR/$test" || RC=1
done

echo
echo "==> app log (tail):"
tail -n 15 "$WORKDIR/app.log" 2>/dev/null || true
exit $RC
