#!/usr/bin/env node
// End-to-end test of the API without email (MAIL_PROVIDER=none): accounts are
// verified at once, the endpoints that work through emailed links are not
// registered, and a user's own email change takes effect at once.
//
//   MAIL_PROVIDER=none bash test/e2e/run-local.sh nomail-e2e.mjs
//
// Needs the API at BASE_URL with MAIL_PROVIDER=none and AUTH_ALLOW_REGISTER=true.
// One check also needs psql access to the app's database (DB_* and PSQL, which
// run-local.sh sets); without it that check is skipped.

import { execFileSync } from 'node:child_process';

const BASE = (process.env.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const PASS = 'E2ePassw0rd!';
const stamp = Date.now();

let pass = 0, fail = 0;
const failures = [];
function check(cond, label, detail) {
  if (cond) { pass++; console.log(`  \x1b[32m✓\x1b[0m ${label}`); return; }
  fail++; failures.push(label);
  console.log(`  \x1b[31m✗\x1b[0m ${label}`);
  if (detail !== undefined) console.log(`      → ${JSON.stringify(detail)}`);
}

async function api(method, path, body, token) {
  const headers = {};
  if (body) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = 'Bearer ' + token;
  const res = await fetch(BASE + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  const text = await res.text();
  let json = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = { raw: text }; }
  return { status: res.status, json };
}

// Runs one SQL statement against the app's DB; false when psql is not available.
function runSQL(statement) {
  try {
    execFileSync(process.env.PSQL || 'psql', [
      '-h', process.env.DB_HOST || '127.0.0.1',
      '-p', String(process.env.DB_PORT || 5432),
      '-U', process.env.DB_USER || 'postgres',
      '-d', process.env.DB_NAME || 'template_backend',
      '-v', 'ON_ERROR_STOP=1',
      '-c', statement,
    ], { env: { ...process.env, PGPASSWORD: process.env.DB_PASSWORD || 'postgres' }, stdio: 'pipe' });
    return true;
  } catch {
    return false;
  }
}

async function main() {
  console.log(`E2E without email against ${BASE}`);
  const email = `e2e_nomail_${stamp}@example.com`;
  const newEmail = `e2e_nomail_new_${stamp}@example.com`;

  console.log('\n\x1b[1mregister and log in at once\x1b[0m');
  let r = await api('POST', '/v1/auth/register', { email, password: PASS, name: 'E2E No Mail' });
  check(r.status === 201, `POST /v1/auth/register -> 201`, r);
  r = await api('POST', '/v1/auth/login', { email, password: PASS });
  let access = r.json?.data?.access_token;
  const refresh = r.json?.data?.refresh_token;
  check(r.status === 200 && !!access, `login right after registering -> 200, no link needed`, r);
  r = await api('GET', '/v1/auth/me', undefined, access);
  check(r.status === 200 && !!r.json?.data?.email_verified_at, `GET /v1/auth/me -> email_verified_at is set`, r);

  // a user left unverified before the switch to none still gets in
  if (runSQL(`UPDATE "user".users SET email_verified_at = NULL WHERE email = '${email}';`)) {
    r = await api('POST', '/v1/auth/refresh', { refresh_token: refresh });
    const refreshed = r.status;
    r = await api('POST', '/v1/auth/login', { email, password: PASS });
    check(refreshed === 200 && r.status === 200, `an unverified user (set via psql): refresh and login -> 200`, { refresh: refreshed, login: r.status });
  } else {
    console.log('  (skipped: psql unavailable, the unverified-user check needs it)');
  }

  console.log('\n\x1b[1mthe email link endpoints are not registered\x1b[0m');
  for (const [path, body] of [
    ['/v1/auth/verify-email', { token: 'x' }],
    ['/v1/auth/verify-email/resend', { email }],
    ['/v1/auth/forgot-password', { email }],
    ['/v1/auth/reset-password', { token: 'x', password: PASS }],
    ['/v1/auth/confirm-email', { token: 'x' }],
  ]) {
    r = await api('POST', path, body);
    check(r.status === 404, `POST ${path} -> 404`, r);
  }

  console.log('\n\x1b[1mchange your own email at once\x1b[0m');
  r = await api('POST', '/v1/auth/change-email', { email: newEmail }, access);
  check(r.status === 403 && r.json?.error === 'sudo_required', `POST /v1/auth/change-email without sudo -> 403 sudo_required`, r);
  r = await api('POST', '/v1/auth/sudo', { password: PASS }, access);
  access = r.json?.data?.access_token;
  r = await api('POST', '/v1/auth/change-email', { email: 'admin@example.com' }, access);
  check(r.status === 409, `with sudo, an email another user has -> 409`, r);
  r = await api('POST', '/v1/auth/change-email', { email: newEmail.toUpperCase() }, access);
  check(r.status === 200, `with sudo, POST /v1/auth/change-email -> 200 (no link)`, r);
  r = await api('GET', '/v1/auth/me', undefined, access);
  check(r.status === 200 && r.json?.data?.email === newEmail && !!r.json.data.email_verified_at,
    `the session keeps working and shows the new, verified email`, r);
  r = await api('POST', '/v1/auth/login', { email: newEmail, password: PASS });
  check(r.status === 200, `login with the new email -> 200`, r);
  r = await api('POST', '/v1/auth/login', { email, password: PASS });
  check(r.status === 401, `login with the old email -> 401`, r);

  console.log(`\n\x1b[1mSummary:\x1b[0m ${pass} passed, ${fail} failed`);
  if (fail > 0) {
    console.log('Failed:');
    for (const f of failures) console.log(`  - ${f}`);
    process.exit(1);
  }
  console.log('\x1b[32mAll checks passed.\x1b[0m');
}

main().catch((e) => { console.error('Fatal:', e); process.exit(2); });
