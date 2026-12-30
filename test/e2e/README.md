# End-to-end API test

A fetch-based end-to-end test that walks the real production flow:

```
register → login → me/devices/refresh rotation + JWT checks + permission gate → user CRUD
→ master CRUD → template CRUD → change-password/logout → devices/logout-all
→ change-password?logout=true → concurrent rate limit
```

It is a plain Node script (`api-e2e.mjs`) using the built-in `fetch` — **no npm install**. It hits a
running API over HTTP; every API interaction is an HTTP call.

## Quick start (one command, ephemeral DB)

```bash
./test/e2e/run-local.sh
```

This spins up a throwaway PostgreSQL cluster, builds and boots `cmd/api` (which auto-runs the
merged migrations and seeds the default admin), runs the test, prints a `passed/failed` summary,
and tears everything down. Requires `go`, `node` (18+), and PostgreSQL server binaries
(`initdb`/`postgres`/`psql`) installed locally.

The runner also sets what the test needs from the app:

- `SECRET_KEY` — a 32+ character test key (the API refuses to start without one). The test uses
  it to sign its own tokens and check that other algorithms and tokens without `exp` are rejected.
- `AUTH_ALLOW_REGISTER=true` — the test creates its users through `POST /v1/auth/register`.
- `TRUSTED_PROXY_HEADER=X-Forwarded-For` and `TRUSTED_PROXIES=127.0.0.1` — each test section sends
  its own client IP in `X-Forwarded-For`, so the 10/min auth rate limit applies per section.
- `APP_ENV=development` and `MAIL_PROVIDER=log` — emails are written to the app log instead of
  being sent, and `APP_LOG` (the log's path) lets the test read the verification and reset links.
  The app therefore runs in development mode: 500 responses carry the error, and `/docs` is served.

## Against an already-running server

```bash
BASE_URL=http://127.0.0.1:8080 \
DB_HOST=127.0.0.1 DB_PORT=5432 DB_USER=postgres DB_PASSWORD=postgres DB_NAME=template_backend \
SECRET_KEY=<the server's key> \
node test/e2e/api-e2e.mjs
```

- `BASE_URL` — API base URL (default `http://127.0.0.1:8080`).
- `DB_*` — connection to the **same** database the API uses. Used only for the one non-HTTP step:
  promoting a freshly-registered user to `role=admin` (so the admin-only write endpoints can be
  exercised). `PSQL` overrides the `psql` binary path.
- `SECRET_KEY` — optional; without it the self-signed JWT checks are skipped.
- `APP_LOG` — the server's log file, when it runs with `MAIL_PROVIDER=log`; the email
  verification and password reset checks read their links from it, and are skipped without it.
  Users of the other flows are marked verified with SQL, so `psql` is needed for those too.
- The server needs `AUTH_ALLOW_REGISTER=true`, and the trusted-proxy settings above, or the
  later sections will hit the rate limit.

## Why the admin promote step?

All write endpoints (`POST/PUT/DELETE` on user/master/template) require `role=admin`, but
`POST /v1/auth/register` always creates `role=user`, and the seeded admin's plaintext password is
not known. So the test registers a user and promotes it via a single
`UPDATE "user".users SET role='admin'` against the test database. If `psql`/the DB is unreachable,
the admin-only CRUD blocks are skipped with a warning and the read/permission assertions still run.

## Without email

`nomail-e2e.mjs` checks the API with `MAIL_PROVIDER=none`: an account logs in right
after registering, the endpoints that work through emailed links answer 404, and
`POST /v1/auth/change-email` changes the email at once. `run-local.sh` keeps a
`MAIL_PROVIDER` that is already set, so:

```bash
MAIL_PROVIDER=none ./test/e2e/run-local.sh nomail-e2e.mjs
```

CI runs it after the main suite.

## Notes

- Uploads are not covered: no object store is bundled. Point `S3_*` at a store and test them
  separately.
- Exit code is non-zero if any assertion fails (CI-friendly).
