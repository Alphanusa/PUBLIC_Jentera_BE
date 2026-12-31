#!/usr/bin/env bash
# Runs the Go tests with the repository tests enabled: starts a throwaway PostgreSQL,
# points TEST_DATABASE_URL at it, runs go test, then tears everything down. The tests
# migrate the database themselves.
#
# Usage:   ./test/run-go-tests.sh [go test arguments]   (default: ./...)
#          e.g. ./test/run-go-tests.sh -race -count=1 ./internal/modules/auth/...
# Needs:   go and PostgreSQL server binaries (initdb/postgres/psql) installed.
# Nothing is left behind: the temp cluster lives in a mktemp dir removed on exit.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"
# start_postgres and stop_postgres
source "$REPO_ROOT/test/postgres.sh"

command -v go >/dev/null || { echo "ERROR: go not found"; exit 1; }

# --- config (override via env); the port differs from run-local.sh's, so both can run at once ---
PGPORT="${PGPORT:-55433}"
DB_NAME="${DB_NAME:-jentera_test}"
DB_USER="${DB_USER:-postgres}"

WORKDIR="$(mktemp -d)"
cleanup() {
  set +e
  stop_postgres
  wait 2>/dev/null
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

start_postgres

export TEST_DATABASE_URL="postgres://$DB_USER@127.0.0.1:$PGPORT/$DB_NAME?sslmode=disable"
echo "==> go test ${*:-./...}"
go test "${@:-./...}"

# The same queries on the database of the Local workspace.
if [ $# -eq 0 ]; then
  TEST_DATABASE_URL=sqlite: go test ./internal/modules/audit/repository ./internal/modules/connection/repository
fi
