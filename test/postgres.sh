# Starts a throwaway PostgreSQL cluster for the test runners (test/e2e/run-local.sh and
# test/run-go-tests.sh). Source this file, then call start_postgres; call stop_postgres
# from the caller's exit trap.
#
# The caller sets WORKDIR (an empty temp dir it removes on exit; the cluster lives in
# $WORKDIR/pgdata), PGPORT, DB_NAME, and DB_USER. start_postgres sets PGBIN, the
# directory of the PostgreSQL binaries, so the caller can use "$PGBIN/psql".
# Needs the PostgreSQL server binaries (initdb/postgres/psql) installed.

start_postgres() {
  # --- locate PostgreSQL server binaries (may not be on PATH) ---
  PGBIN=""
  for d in /usr/lib/postgresql/*/bin /usr/pgsql-*/bin /usr/local/pgsql/bin; do
    [ -x "$d/initdb" ] && PGBIN="$d" && break
  done
  if [ -z "$PGBIN" ] && command -v initdb >/dev/null 2>&1; then
    PGBIN="$(dirname "$(command -v initdb)")"
  fi
  [ -n "$PGBIN" ] || { echo "ERROR: PostgreSQL server binaries (initdb) not found."; exit 1; }
  echo "Postgres bin: $PGBIN"

  # The PostgreSQL server (initdb/postgres) refuses to run as root. When we are root,
  # run those under an unprivileged OS account. Client tools (psql/pg_isready) and the Go
  # app run fine as root. Override the account with PG_OS_USER.
  PG_OS_USER="${PG_OS_USER:-postgres}"
  RUN_PG=""
  if [ "$(id -u)" -eq 0 ]; then
    getent passwd "$PG_OS_USER" >/dev/null || { echo "ERROR: running as root but OS user '$PG_OS_USER' not found"; exit 1; }
    RUN_PG="runuser -u $PG_OS_USER --"
    echo "Running server as OS user: $PG_OS_USER"
    # The server runs as $PG_OS_USER, so it must own the data + socket dir.
    chown -R "$PG_OS_USER" "$WORKDIR"
  fi
  PGDATA="$WORKDIR/pgdata"

  echo "==> initdb"
  $RUN_PG "$PGBIN/initdb" -D "$PGDATA" -U "$DB_USER" --auth=trust >/dev/null

  echo "==> start postgres on 127.0.0.1:$PGPORT"
  $RUN_PG "$PGBIN/postgres" -D "$PGDATA" -p "$PGPORT" -k "$WORKDIR" -c listen_addresses=127.0.0.1 \
    > "$WORKDIR/pg.log" 2>&1 &
  for i in $(seq 1 60); do
    "$PGBIN/pg_isready" -h 127.0.0.1 -p "$PGPORT" -U "$DB_USER" >/dev/null 2>&1 && break
    sleep 0.5
    [ "$i" -eq 60 ] && { echo "ERROR: postgres not ready"; cat "$WORKDIR/pg.log"; exit 1; }
  done

  echo "==> create database $DB_NAME"
  "$PGBIN/psql" -h 127.0.0.1 -p "$PGPORT" -U "$DB_USER" -d postgres -c "CREATE DATABASE $DB_NAME;" >/dev/null
}

# stop_postgres stops the cluster, if start_postgres got as far as creating it. It
# checks $WORKDIR rather than PGDATA, which may be set in the caller's environment
# for another cluster.
stop_postgres() {
  [ -d "$WORKDIR/pgdata" ] && $RUN_PG "$PGBIN/pg_ctl" -D "$WORKDIR/pgdata" -m immediate stop >/dev/null 2>&1
}
