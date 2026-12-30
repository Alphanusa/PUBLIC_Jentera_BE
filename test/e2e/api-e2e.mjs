#!/usr/bin/env node
// End-to-end API test for the `template` modular-monolith backend.
//
// Drives the REAL production flow purely over HTTP with the built-in fetch:
//   register -> login -> auth checks -> user/master/template CRUD -> change-password/logout.
//
// Requirements:
//   * A running instance of the API (default http://127.0.0.1:8080; override with BASE_URL).
//   * Node 18+ (uses global fetch). No npm install needed.
//
// Admin bootstrap note:
//   Every write endpoint (POST/PUT/DELETE on user/master/template) needs a permission of
//   the admin group, but POST /v1/auth/register always joins the default group, and the
//   seeded admin's plaintext password is not known. So this test registers a normal user
//   and then adds it to the admin group via a single SQL statement against the SAME
//   database the app uses (psql). This is
//   the ONLY non-HTTP step; every API interaction below goes through fetch. If psql / the DB
//   is unreachable, the admin-only CRUD blocks are skipped (loudly), and the read/permission
//   assertions still run.
//
// DB env used for the promote step (same vars the app reads):
//   DB_HOST DB_PORT DB_USER DB_PASSWORD DB_NAME ; PSQL overrides the psql binary path.

import { execFileSync } from 'node:child_process';
import { createHmac } from 'node:crypto';
import { readFileSync } from 'node:fs';

const BASE = (process.env.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const PASS = 'E2ePassw0rd!';                 // >= 8 chars, satisfies validator
const stamp = Date.now();
const adminEmail = `e2e_admin_${stamp}@example.com`;
const userEmail  = `e2e_user_${stamp}@example.com`;
// A valid address of 113 characters, longer than the 100 the email columns hold.
const longEmail = `${'e'.repeat(60)}@${'x'.repeat(40)}.example.com`;

let pass = 0, fail = 0;
const failures = [];

function check(cond, label, detail) {
  if (cond) {
    pass++;
    console.log(`  \x1b[32m✓\x1b[0m ${label}`);
  } else {
    fail++;
    failures.push(label);
    console.log(`  \x1b[31m✗\x1b[0m ${label}`);
    if (detail !== undefined) console.log(`      → ${JSON.stringify(detail)}`);
  }
}

// Each section() gets its own client IP (sent as X-Forwarded-For; run-local.sh trusts
// 127.0.0.1 as a proxy), so the per-IP auth rate limit applies per section.
let sectionNo = 0;

// req sends one request. With opts.session ({ access, refresh, password }), it acts
// like a client app: a 401 "permissions_changed" refreshes the session, a 403
// "sudo_required" confirms the password (as if the user typed it), and the request
// is retried.
async function req(method, path, opts = {}) {
  if (!opts.session) return send(method, path, opts);
  const sess = opts.session;
  let res = await send(method, path, { ...opts, token: sess.access });
  for (let attempt = 0; attempt < 2; attempt++) {
    if (res.status === 401 && res.json?.error === 'permissions_changed') {
      const ref = await send('POST', '/v1/auth/refresh', { body: { refresh_token: sess.refresh } });
      if (ref.status !== 200) return res;
      sess.access = ref.json.data.access_token;
      sess.refresh = ref.json.data.refresh_token;
      sess.refreshes = (sess.refreshes || 0) + 1;
    } else if (res.status === 403 && res.json?.error === 'sudo_required' && sess.password) {
      const sudo = await send('POST', '/v1/auth/sudo', { token: sess.access, body: { password: sess.password } });
      if (sudo.status !== 200) return res;
      sess.access = sudo.json.data.access_token;
      sess.sudos = (sess.sudos || 0) + 1;
    } else {
      return res;
    }
    res = await send(method, path, { ...opts, token: sess.access });
  }
  return res;
}

async function send(method, path, opts = {}) {
  const headers = { 'X-Forwarded-For': opts.ip || `198.51.100.${sectionNo}`, ...opts.headers };
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
  if (opts.token) headers['Authorization'] = 'Bearer ' + opts.token;
  let res;
  try {
    res = await fetch(BASE + path, {
      method,
      headers,
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    });
  } catch (e) {
    return { status: 0, json: null, error: e.message };
  }
  const text = await res.text();
  let json = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = { raw: text }; }
  return { status: res.status, json, headers: res.headers };
}

// The single non-HTTP step: add a freshly-registered user to the admin group in the app's DB.
function promoteToAdmin(email) {
  const psql = process.env.PSQL || 'psql';
  const args = [
    '-h', process.env.DB_HOST || '127.0.0.1',
    '-p', String(process.env.DB_PORT || 5432),
    '-U', process.env.DB_USER || 'postgres',
    '-d', process.env.DB_NAME || 'template_backend',
    '-v', 'ON_ERROR_STOP=1',
    '-c', `INSERT INTO auth.user_groups (user_id, group_id) SELECT u.id, g.id FROM "user".users u, auth.groups g WHERE u.email='${email}' AND g.name='admin';`,
  ];
  try {
    execFileSync(psql, args, {
      env: { ...process.env, PGPASSWORD: process.env.DB_PASSWORD || 'postgres' },
      stdio: 'pipe',
    });
    return true;
  } catch (e) {
    const msg = (e.stderr?.toString() || e.message || '').split('\n')[0];
    console.warn(`  \x1b[33m!\x1b[0m promote-to-admin via psql failed: ${msg}`);
    console.warn('    admin-only CRUD blocks will be skipped');
    return false;
  }
}

// Runs one SQL statement against the app's DB, like promoteToAdmin; false when psql fails.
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
  } catch (e) {
    console.warn(`  \x1b[33m!\x1b[0m psql failed: ${(e.stderr?.toString() || e.message || '').split('\n')[0]}`);
    return false;
  }
}

// Confirms a user's email straight in the DB, for the flows that do not test the
// email links themselves (login refuses unverified users).
const markVerified = (email) => runSQL(`UPDATE "user".users SET email_verified_at = now() WHERE email = '${email}' AND email_verified_at IS NULL;`);

// A user gets at most one link of each kind per minute; this moves the user's
// links a minute into the past, so the next request sends a new one.
const backdateLinks = (email) => runSQL(`UPDATE auth.email_tokens SET created_at = created_at - interval '1 minute' WHERE email = '${email}';`);

// With MAIL_PROVIDER=log the app writes each email as one line of its log (APP_LOG,
// exported by run-local.sh). mailedTokens returns the tokens of the links to path
// (such as /verify-email) sent to email, oldest first.
function mailedTokens(email, path) {
  if (!process.env.APP_LOG) return [];
  const tokens = [];
  for (const line of readFileSync(process.env.APP_LOG, 'utf8').split('\n')) {
    const m = line.includes(` to=${email} `) && line.match(new RegExp(`${path}\\?token=([A-Za-z0-9_-]+)`));
    if (m) tokens.push(m[1]);
  }
  return tokens;
}

// Waits up to 5 seconds for the n-th such link (some emails are sent after the
// response) and returns its token, or undefined.
async function mailedToken(email, path, n = 1) {
  for (let i = 0; i < 50; i++) {
    const tokens = mailedTokens(email, path);
    if (tokens.length >= n) return tokens[n - 1];
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  return undefined;
}

// Waits up to 5 seconds for an email to email whose log line contains text, and
// returns that line, or undefined.
async function mailedLine(email, text) {
  for (let i = 0; i < 50; i++) {
    const lines = process.env.APP_LOG ? readFileSync(process.env.APP_LOG, 'utf8').split('\n') : [];
    const line = lines.find((l) => l.includes(` to=${email} `) && l.includes(text));
    if (line) return line;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  return undefined;
}

// Every key in a JSON body is snake_case; returns the first key that is not.
function nonSnakeKey(value) {
  if (Array.isArray(value)) { for (const v of value) { const k = nonSnakeKey(v); if (k) return k; } return null; }
  if (value && typeof value === 'object') {
    for (const [k, v] of Object.entries(value)) {
      if (!/^[a-z0-9]+(_[a-z0-9]+)*$/.test(k)) return k;
      const inner = nonSnakeKey(v); if (inner) return inner;
    }
  }
  return null;
}
// UUIDv7: the version digit (13th hex digit) is 7.
const isUUIDv7 = (id) => typeof id === 'string' && /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(id);

function section(title) { sectionNo++; console.log(`\n\x1b[1m${title}\x1b[0m`); }

// Signs a JWT with the app's SECRET_KEY (only available when the runner exports it),
// so the test can check which algorithms and claims the API accepts.
function signJwt(alg, payload) {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url');
  const head = b64({ alg, typ: 'JWT' });
  const body = b64(payload);
  const hash = { HS256: 'sha256', HS512: 'sha512' }[alg];
  const sig = createHmac(hash, process.env.SECRET_KEY).update(`${head}.${body}`).digest('base64url');
  return `${head}.${body}.${sig}`;
}

async function main() {
  // The email sections read links from the log sender's lines; without email they
  // would fail for want of links rather than for a bug.
  if (process.env.MAIL_PROVIDER === 'none') {
    console.error('api-e2e.mjs needs the log sender; run nomail-e2e.mjs for MAIL_PROVIDER=none');
    process.exit(1);
  }
  console.log(`E2E against ${BASE}`);

  section('health');
  let r = await req('GET', '/health');
  check(r.status === 200, `GET /health -> 200`, r.status);
  check(!!r.headers?.get('x-request-id'), `response carries X-Request-ID header`);
  r = await req('GET', '/health', { headers: { TZ: 'Not/AZone' } });
  check(r.status === 200, `GET /health with a malformed TZ header -> 200 (header ignored)`, r.status);
  r = await req('GET', '/livez');
  check(r.status === 200, `GET /livez -> 200`, r.status);
  r = await req('GET', '/readyz');
  check(r.status === 200 && r.json?.data?.database === 'ok' && r.json?.data?.cache === 'ok',
    `GET /readyz -> 200, database and cache ok`, { status: r.status, json: r.json });

  section('auth: register');
  r = await req('POST', '/v1/auth/register', { body: { email: adminEmail, password: PASS, name: 'E2E Admin' } });
  check(r.status === 201, `POST /v1/auth/register (admin) -> 201`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/register', { body: { email: userEmail, password: PASS, name: 'E2E User' } });
  check(r.status === 201, `POST /v1/auth/register (user) -> 201`, { status: r.status, json: r.json });
  // duplicate email should be rejected
  r = await req('POST', '/v1/auth/register', { body: { email: userEmail, password: PASS, name: 'Dup' } });
  check(r.status >= 400, `duplicate register -> rejected (>=400)`, r.status);
  // Text longer than its column is a 400, not a database error answered with 500.
  r = await req('POST', '/v1/auth/register', { body: { email: `e2e_long_${stamp}@example.com`, password: PASS, name: 'n'.repeat(101) } });
  check(r.status === 400 && r.json?.errors?.[0]?.field === 'name' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '100',
    `register with a 101-character name -> 400 {field: name, rule: max, param: 100}, not 500`, { status: r.status, json: r.json });

  section('promote to admin (DB harness step)');
  const canAdmin = promoteToAdmin(adminEmail);
  check(true, canAdmin ? 'promoted admin user via psql' : 'psql unavailable (admin blocks skipped)');
  // The email links are tested in the next section; these users skip them.
  check(markVerified(adminEmail) && markVerified(userEmail), `mark the registered users verified via psql`);

  section('auth: email verification');
  const verifyEmail = `e2e_verify_${stamp}@example.com`;
  if (process.env.APP_LOG) {
    r = await req('POST', '/v1/auth/register', { body: { email: verifyEmail, password: PASS, name: 'E2E Verify' } });
    const firstToken = await mailedToken(verifyEmail, '/verify-email');
    check(r.status === 201 && !!firstToken, `register sends a verification link (read from the app log)`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: 'wrongpass123' } });
    check(r.status === 401, `unverified user with a wrong password -> 401, not 403`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: PASS } });
    check(r.status === 403 && r.json?.error === 'email_not_verified', `unverified user with the right password -> 403 email_not_verified`, { status: r.status, json: r.json });

    r = await req('POST', '/v1/auth/verify-email/resend', { body: { email: verifyEmail } });
    const resent = { status: r.status, json: r.json };
    await new Promise((resolve) => setTimeout(resolve, 500));
    check(r.status === 202 && mailedTokens(verifyEmail, '/verify-email').length === 1,
      `resend within a minute of the last link -> 202, but no new link`, { resent, links: mailedTokens(verifyEmail, '/verify-email').length });
    backdateLinks(verifyEmail);
    r = await req('POST', '/v1/auth/verify-email/resend', { body: { email: verifyEmail } });
    const secondToken = await mailedToken(verifyEmail, '/verify-email', 2);
    check(r.status === 202 && !!secondToken && secondToken !== firstToken, `a minute later, POST /v1/auth/verify-email/resend -> 202 and a new link`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/verify-email', { body: { token: firstToken } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the older link stops working -> 400 invalid_token`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/verify-email', { body: { token: secondToken } });
    check(r.status === 200, `POST /v1/auth/verify-email with the newest link -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/verify-email', { body: { token: secondToken } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the same link again -> 400 (single use)`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: PASS } });
    check(r.status === 200 && !!r.json?.data?.access_token, `after verifying, login -> 200`, { status: r.status, json: r.json });

    // a verified account and no account get the unverified account's answer, and
    // no link (the backdating rules out the one-minute wait as the reason)
    section('auth: resend answers every email alike');
    backdateLinks(verifyEmail);
    r = await req('POST', '/v1/auth/verify-email/resend', { body: { email: verifyEmail } });
    const forVerified = { status: r.status, json: r.json };
    r = await req('POST', '/v1/auth/verify-email/resend', { body: { email: `nobody_${stamp}@example.com` } });
    const forNobody = { status: r.status, json: r.json };
    check(JSON.stringify(forVerified) === JSON.stringify(resent) && JSON.stringify(forNobody) === JSON.stringify(resent),
      `resend for a verified account and for no account -> the same 202 body`, { resent, forVerified, forNobody });
    await new Promise((resolve) => setTimeout(resolve, 500));
    check(mailedTokens(verifyEmail, '/verify-email').length === 2, `resend sends nothing to a verified account`, mailedTokens(verifyEmail, '/verify-email'));
  } else {
    console.log('  (skipped: APP_LOG not set, the links cannot be read)');
  }

  section('auth: an expired verification link');
  const expiredEmail = `e2e_expired_${stamp}@example.com`;
  if (process.env.APP_LOG) {
    await req('POST', '/v1/auth/register', { body: { email: expiredEmail, password: PASS, name: 'E2E Expired' } });
    const token = await mailedToken(expiredEmail, '/verify-email');
    check(!!token && runSQL(`UPDATE auth.email_tokens SET expires_at = now() - interval '1 second' WHERE email = '${expiredEmail}';`),
      `register, then move the link's expiry into the past via psql`, token);
    r = await req('POST', '/v1/auth/verify-email', { body: { token } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `an expired link -> 400 invalid_token`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: APP_LOG not set, the links cannot be read)');
  }

  section('auth: login');
  r = await req('POST', '/v1/auth/login', { body: { email: adminEmail, password: PASS, device_name: 'e2e-admin' } });
  const admin = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token, password: PASS };
  check(r.status === 200 && !!admin.access, `POST /v1/auth/login (admin) -> access_token`, { status: r.status, json: r.json });

  r = await req('POST', '/v1/auth/login', { body: { email: userEmail, password: PASS, device_name: 'e2e-user' } });
  const user = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token, password: PASS };
  check(r.status === 200 && !!user.access, `POST /v1/auth/login (user) -> access_token`, { status: r.status, json: r.json });
  check(!!user.refresh, `login returns data.refresh_token`, r.json?.data);

  const claimsOf = (jwt) => JSON.parse(Buffer.from(jwt.split('.')[1], 'base64url').toString());
  const userClaims = claimsOf(user.access);
  check(typeof userClaims.perm === 'string' && Number.isInteger(userClaims.pv) && /^[0-9a-f]{8}$/.test(userClaims.pc) && !('role' in userClaims),
    `access token carries perm, pv, pc and no role`, userClaims);

  // wrong password must fail
  r = await req('POST', '/v1/auth/login', { body: { email: userEmail, password: 'wrongpass123' } });
  check(r.status === 401, `login wrong password -> 401`, r.status);

  // unknown email must look exactly like a wrong password (no account enumeration)
  r = await req('POST', '/v1/auth/login', { body: { email: `nobody_${stamp}@example.com`, password: 'wrongpass123' } });
  check(r.status === 401, `login unknown email -> 401 (same as wrong password)`, r.status);

  r = await req('POST', '/v1/auth/login', { body: { email: userEmail.toUpperCase(), password: PASS } });
  check(r.status === 200, `login with upper-case email -> 200 (emails are case-insensitive)`, r.status);

  r = await req('POST', '/v1/auth/login', { body: { email: userEmail, password: PASS, device_name: 'd'.repeat(256) } });
  check(r.status === 400 && r.json?.errors?.[0]?.field === 'device_name' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '255',
    `login with a 256-character device_name -> 400 {field: device_name, rule: max, param: 255}, not 500`, { status: r.status, json: r.json });

  section('auth: lockout after 5 failed logins');
  const lockedEmail = `e2e_locked_${stamp}@example.com`;
  await req('POST', '/v1/auth/register', { body: { email: lockedEmail, password: PASS, name: 'E2E Locked' } });
  const wrong = [];
  for (let i = 0; i < 5; i++) {
    // the count is per email, whatever its letter case
    r = await req('POST', '/v1/auth/login', { body: { email: i % 2 ? lockedEmail.toUpperCase() : lockedEmail, password: 'wrongpass123' } });
    wrong.push(r.status);
  }
  check(wrong.every((s) => s === 401), `5 wrong passwords -> 401 each`, wrong);
  r = await req('POST', '/v1/auth/login', { body: { email: lockedEmail, password: PASS }, headers: { Origin: 'http://frontend.example' } });
  const retryAfter = r.headers?.get('retry-after');
  check(r.status === 429 && r.json?.error === 'account_locked' && /^\d+$/.test(retryAfter ?? '') && Number(retryAfter) > 0 && Number(retryAfter) <= 900,
    `then the right password -> 429 account_locked, Retry-After 1..900 seconds`, { status: r.status, json: r.json, retryAfter });
  check(/(^|,\s*)retry-after(\s*,|$)/i.test(r.headers?.get('access-control-expose-headers') ?? ''),
    `CORS exposes Retry-After, so a browser frontend can read it`, r.headers?.get('access-control-expose-headers'));
  // an unknown email locks the same way (no account enumeration); its own IP keeps
  // these requests under the per-IP limit
  const nobody = `nobody_locked_${stamp}@example.com`;
  for (let i = 0; i < 5; i++) await req('POST', '/v1/auth/login', { body: { email: nobody, password: 'wrongpass123' }, ip: '203.0.113.1' });
  r = await req('POST', '/v1/auth/login', { body: { email: nobody, password: 'wrongpass123' }, ip: '203.0.113.1' });
  check(r.status === 429 && r.json?.error === 'account_locked' && !!r.headers?.get('retry-after'),
    `an unknown email after 5 failures -> 429 account_locked, like an existing one`, { status: r.status, json: r.json });
  // an admin lifts the lock
  if (canAdmin && admin.access) {
    markVerified(lockedEmail); // this flow logs in as the user
    r = await req('GET', '/v1/user?size=1000', { session: admin });
    const lockedId = (r.json?.data ?? []).find((u) => u.email === lockedEmail)?.id;
    r = await req('DELETE', `/v1/auth/users/${lockedId}/lockout`, { session: user });
    check(!!lockedId && r.status === 403 && r.json?.error === 'Forbidden', `a user without auth.user.update: DELETE /v1/auth/users/:id/lockout -> 403 Forbidden`, { status: r.status, json: r.json });
    r = await req('DELETE', `/v1/auth/users/${lockedId}/lockout`, { token: admin.access });
    check(r.status === 403 && r.json?.error === 'sudo_required', `admin unlock without sudo -> 403 sudo_required`, { status: r.status, json: r.json });
    r = await req('DELETE', '/v1/auth/users/00000000-0000-7000-8000-000000000000/lockout', { session: admin });
    check(r.status === 404, `unlock an unknown user -> 404`, { status: r.status, json: r.json });
    r = await req('DELETE', `/v1/auth/users/${lockedId}/lockout`, { session: admin });
    check(r.status === 200, `admin with sudo: DELETE /v1/auth/users/:id/lockout -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: lockedEmail, password: PASS } });
    check(r.status === 200, `after the unlock, login with the right password -> 200`, { status: r.status, json: r.json });
  } else {
    console.log('  (unlock skipped: no admin token)');
  }

  section('auth: me / devices / refresh / permission gate');
  r = await req('GET', '/v1/auth/me', { session: user });
  check(r.status === 200 && r.json?.data?.email === userEmail, `GET /v1/auth/me -> own email`, r.json?.data);
  check(JSON.stringify(r.json?.data?.permissions) === JSON.stringify(['master.master.read', 'template.template.read', 'user.user.list']),
    `GET /v1/auth/me -> the default group's permissions`, r.json?.data?.permissions);
  check(nonSnakeKey(r.json) === null && !('deleted_at' in (r.json?.data ?? {})) && !('password' in (r.json?.data ?? {})),
    `GET /v1/auth/me -> snake_case, no deleted_at or password`, r.json?.data);
  check(isUUIDv7(r.json?.data?.id), `user registered through the API has a UUIDv7 id`, r.json?.data?.id);
  const userId = r.json?.data?.id;

  if (process.env.SECRET_KEY && userId) {
    const now = Math.floor(Date.now() / 1000);
    const { exp: _exp, ...claims } = userClaims;
    r = await req('GET', '/v1/auth/me', { token: signJwt('HS256', { ...claims, exp: now + 300 }) });
    check(r.status === 200, `self-signed HS256 token with exp -> 200 (control)`, r.status);
    r = await req('GET', '/v1/auth/me', { token: signJwt('HS512', { ...claims, exp: now + 300 }) });
    check(r.status === 401, `token signed with HS512 -> 401 (algorithm pinned)`, r.status);
    r = await req('GET', '/v1/auth/me', { token: signJwt('HS256', claims) });
    check(r.status === 401, `token without exp -> 401`, r.status);
  } else {
    console.log('  \x1b[33m!\x1b[0m SECRET_KEY not exported: JWT algorithm/exp checks skipped');
  }

  r = await req('GET', '/v1/auth/devices', { session: user });
  check(r.status === 200 && Array.isArray(r.json?.data), `GET /v1/auth/devices -> array`, { status: r.status });
  check(!JSON.stringify(r.json?.data ?? '').includes(user.refresh), `devices response does not contain the refresh token`);
  check(nonSnakeKey(r.json) === null && r.json?.data?.[0]?.device_name === 'e2e-user' && isUUIDv7(r.json?.data?.[0]?.id),
    `devices are snake_case with device_name and UUIDv7 session ids`, r.json?.data?.[0]);

  // refresh rotates the token: the response carries a new one and the old one dies
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: user.refresh } });
  const rotated = r.json?.data?.refresh_token;
  const rotatedAccess = r.json?.data?.access_token;
  check(r.status === 200 && !!rotatedAccess && !!rotated && rotated !== user.refresh,
    `POST /v1/auth/refresh -> new access_token + new refresh_token`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: user.refresh } });
  check(r.status === 401, `old refresh token after rotation -> 401`, r.status);
  user.refresh = rotated;
  user.access = rotatedAccess;

  // normal user must be forbidden from an admin-only write
  r = await req('POST', '/v1/template', { session: user, body: { value: 'should-be-forbidden' } });
  check(r.status === 403, `user token POST /v1/template -> 403 (permission gate)`, r.status);

  // a non-admin only sees id and name of other users
  r = await req('GET', '/v1/user?page=1&size=50', { session: user });
  const listed = r.json?.data ?? [];
  check(r.status === 200 && listed.length > 0 && listed.every((u) => Object.keys(u).sort().join() === 'id,name'),
    `non-admin GET /v1/user -> only id and name`, { status: r.status, first: listed[0], meta: r.json?.meta });
  check(typeof r.json?.meta?.total_count === 'number' && r.json.meta.total_count >= listed.length,
    `non-admin GET /v1/user -> pagination meta still counts users`, r.json?.meta);
  // look up another user (the admin) by id, not the caller's own record
  r = await req('GET', '/v1/auth/me', { session: admin });
  const adminId = r.json?.data?.id;
  check(r.json?.data?.permissions?.includes('user.user.delete') && r.json.data.permissions.includes('master.master.create'),
    `admin GET /v1/auth/me -> every permission (admin group holds "*")`, r.json?.data?.permissions);
  r = await req('GET', `/v1/user/${adminId}`, { session: user });
  check(!!adminId && adminId !== userId && r.status === 200 && Object.keys(r.json?.data ?? {}).sort().join() === 'id,name',
    `non-admin GET /v1/user/:id (another user) -> only id and name`, r.json?.data);

  section('user CRUD (admin)');
  if (canAdmin && admin.access) {
    const crudEmail = `e2e_crud_${stamp}@example.com`;
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Crud User', email: crudEmail, password: PASS } });
    const uid = r.json?.data?.id;
    check(r.status === 201 && !!uid, `POST /v1/user -> 201 + ID`, { status: r.status, json: r.json });
    markVerified(crudEmail); // this flow logs in as the user

    r = await req('GET', '/v1/user?page=1&size=10', { session: admin });
    check(r.status === 200 && Array.isArray(r.json?.data) && typeof r.json?.meta?.total_count === 'number',
      `GET /v1/user -> paginated data[] + meta.total_count`, { status: r.status, meta: r.json?.meta });
    check(!!r.json?.data?.[0]?.email, `admin GET /v1/user -> full records (email included)`, r.json?.data?.[0]);

    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Bad Email', email: 'not-an-email', password: PASS } });
    check(r.status === 400, `POST /v1/user with an invalid email -> 400`, { status: r.status, json: r.json });
    check(r.json?.errors?.length === 1 && r.json.errors[0].field === 'email' && r.json.errors[0].rule === 'email',
      `validation error lists the field by its JSON name: {field: email, rule: email}`, r.json);
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Long Email', email: longEmail, password: PASS } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'email' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '100',
      `POST /v1/user with a 113-character email -> 400 {field: email, rule: max, param: 100}, not 500`, { status: r.status, json: r.json });

    const badGroupEmail = `e2e_badgroup_${stamp}@example.com`;
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Bad Group', email: badGroupEmail, password: PASS, group_ids: ['00000000-0000-7000-8000-000000000000'] } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'group_ids' && r.json.errors[0].rule === 'exists',
      `POST /v1/user with an unknown group -> 400 {field: group_ids, rule: exists}`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: badGroupEmail, password: PASS } });
    check(r.status === 401, `the refused user was not created`, r.status);

    r = await req('GET', `/v1/user/${uid}`, { session: admin });
    check(r.status === 200 && r.json?.data?.id === uid, `GET /v1/user/:id -> same ID`, { status: r.status });

    const adminName = (await req('GET', `/v1/user/${adminId}`, { session: admin })).json?.data?.name;
    r = await req('PUT', `/v1/user/${uid}`, { session: admin, body: { name: 'Crud User Renamed', email: crudEmail } });
    check(r.status === 200 && r.json?.data?.name === 'Crud User Renamed', `PUT /v1/user/:id -> updated Name`, { status: r.status, json: r.json });
    // The controller reads the user and hands it to the service: it must be the target, not the caller.
    const target = (await req('GET', `/v1/user/${uid}`, { session: admin })).json?.data;
    const caller = (await req('GET', `/v1/user/${adminId}`, { session: admin })).json?.data;
    check(r.json?.data?.id === uid && target?.name === 'Crud User Renamed' && !!adminName && caller?.name === adminName,
      `admin PUT /v1/user/:id changes the target user, not the caller`, { answered: r.json?.data?.id, uid, target: target?.name, caller: caller?.name, adminName });
    r = await req('PUT', `/v1/user/${uid}`, { session: admin, body: { name: 'n'.repeat(101), email: crudEmail } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'name' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '100',
      `PUT /v1/user/:id with a 101-character name -> 400 {field: name, rule: max, param: 100}, not 500`, { status: r.status, json: r.json });

    // an admin password change ends the user's sessions
    r = await req('POST', '/v1/auth/login', { body: { email: crudEmail, password: PASS, device_name: 'crud' } });
    let crudRefresh = r.json?.data?.refresh_token;
    const crudAccess = r.json?.data?.access_token;
    r = await req('PUT', `/v1/user/${uid}`, { session: admin, body: { name: 'Crud User Renamed', email: crudEmail, password: PASS + 'Y1' } });
    check(r.status === 200, `PUT /v1/user/:id with new password -> 200`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/auth/me', { token: crudAccess });
    check(r.status === 401 && r.json?.error === 'permissions_changed',
      `user's access token after admin password change -> 401 permissions_changed`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/auth/me', { token: admin.access });
    check(r.status === 401 && r.json?.error === 'permissions_changed',
      `every access token issued before the change -> 401 permissions_changed (admin's too)`, { status: r.status, json: r.json });
    const before = admin.refreshes || 0;
    r = await req('GET', '/v1/auth/me', { session: admin });
    check(r.status === 200 && admin.refreshes === before + 1, `refresh after permissions_changed -> new token works`, { status: r.status, refreshes: admin.refreshes });
    r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: crudRefresh } });
    check(!!crudRefresh && r.status === 401, `user's refresh token after admin password change -> 401`, r.status);

    r = await req('POST', '/v1/auth/login', { body: { email: crudEmail, password: PASS + 'Y1', device_name: 'crud' } });
    crudRefresh = r.json?.data?.refresh_token;
    const crudAccess2 = r.json?.data?.access_token;
    check(!!crudRefresh, `login with the new password -> refresh_token`, r.status);

    r = await req('DELETE', `/v1/user/${uid}`, { session: admin });
    check(r.status === 200, `DELETE /v1/user/:id -> 200`, { status: r.status, json: r.json });

    // deleting a user ends their sessions, and their access token stops working
    r = await req('GET', '/v1/auth/me', { token: crudAccess2 });
    check(r.status === 401 && r.json?.error === 'permissions_changed', `deleted user's access token -> 401 permissions_changed`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: crudRefresh } });
    check(r.status === 401, `deleted user's refresh token -> 401`, r.status);

    r = await req('GET', `/v1/user/${uid}`, { session: admin });
    check(r.status >= 400 || !r.json?.data, `GET deleted user -> not found`, { status: r.status });

    // the email of a soft-deleted user can be used again; emails are stored lower-case
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Crud User Again', email: crudEmail.toUpperCase(), password: PASS } });
    const uid2 = r.json?.data?.id;
    check(r.status === 201 && r.json?.data?.email === crudEmail, `re-create user with deleted user's email (upper-case) -> 201, stored lower-case`, { status: r.status, json: r.json });
    if (uid2) await req('DELETE', `/v1/user/${uid2}`, { session: admin });

    // an active email in different letter case is still a duplicate
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'Dup', email: userEmail.toUpperCase(), password: PASS } });
    check(r.status === 409, `create user with existing email in other case -> 409`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: no admin token)');
  }

  section('user: admin-created users and new emails are verified');
  if (canAdmin && admin.access && process.env.APP_LOG) {
    const inviteEmail = `e2e_invite_${stamp}@example.com`;
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'E2E Invite', email: inviteEmail, password: PASS } });
    const inviteId = r.json?.data?.id;
    let token = await mailedToken(inviteEmail, '/verify-email');
    check(r.status === 201 && r.json?.data?.email_verified_at === null && !!token,
      `POST /v1/user -> 201, unverified, and a verification link to the new user`, { status: r.status, json: r.json, token });
    r = await req('POST', '/v1/auth/login', { body: { email: inviteEmail, password: PASS } });
    check(r.status === 403 && r.json?.error === 'email_not_verified', `the new user before opening the link: login -> 403 email_not_verified`, { status: r.status, json: r.json });
    await req('POST', '/v1/auth/verify-email', { body: { token } });
    r = await req('POST', '/v1/auth/login', { body: { email: inviteEmail, password: PASS } });
    const inviteRefresh = r.json?.data?.refresh_token;
    check(r.status === 200, `after opening the link: login -> 200`, { status: r.status, json: r.json });
    await req('POST', '/v1/auth/forgot-password', { body: { email: inviteEmail } });
    const resetToFirst = await mailedToken(inviteEmail, '/reset-password');

    const newEmail = `e2e_invite_new_${stamp}@example.com`;
    r = await req('PUT', `/v1/user/${inviteId}`, { session: admin, body: { name: 'E2E Invite', email: newEmail } });
    token = await mailedToken(newEmail, '/verify-email');
    check(r.status === 200 && r.json?.data?.email_verified_at === null && !!token,
      `PUT /v1/user/:id with a new email -> 200, unverified, and a link to the new address`, { status: r.status, json: r.json, token });
    r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: inviteRefresh } });
    check(!!inviteRefresh && r.status === 401, `the user's session from before the change no longer refreshes -> 401`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: newEmail, password: PASS } });
    check(r.status === 403 && r.json?.error === 'email_not_verified', `login with the new email before its link -> 403 email_not_verified`, { status: r.status, json: r.json });
    await req('POST', '/v1/auth/verify-email', { body: { token } });
    r = await req('POST', '/v1/auth/login', { body: { email: newEmail, password: PASS } });
    check(r.status === 200, `after the new address's link: login -> 200`, { status: r.status, json: r.json });

    // back to the first address: the reset link sent to it earlier stays dead
    r = await req('PUT', `/v1/user/${inviteId}`, { session: admin, body: { name: 'E2E Invite', email: inviteEmail } });
    token = await mailedToken(inviteEmail, '/verify-email', 2);
    r = await req('POST', '/v1/auth/reset-password', { body: { token: resetToFirst, password: PASS } });
    check(!!resetToFirst && r.status === 400 && r.json?.error === 'invalid_token',
      `after changing the email A -> B -> A, a reset link sent to A before -> 400 invalid_token`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/verify-email', { body: { token } });
    check(!!token && r.status === 200, `the link sent to A after the change back works -> 200`, { status: r.status, json: r.json });

    // a password reset makes nobody else refresh (own IP, for the rate limit)
    await req('GET', '/v1/auth/me', { session: admin });
    const adminAccess = admin.access;
    await req('POST', '/v1/auth/forgot-password', { body: { email: inviteEmail }, ip: '203.0.113.4' });
    const resetToken = await mailedToken(inviteEmail, '/reset-password', 2);
    r = await req('POST', '/v1/auth/reset-password', { body: { token: resetToken, password: PASS }, ip: '203.0.113.4' });
    const afterReset = await req('GET', '/v1/auth/me', { token: adminAccess });
    check(!!resetToken && r.status === 200 && afterReset.status === 200,
      `a password reset -> 200, and other users' access tokens keep working`, { status: r.status, me: afterReset.status, json: afterReset.json });
    await req('DELETE', `/v1/user/${inviteId}`, { session: admin });
  } else {
    console.log('  (skipped: no admin token, or APP_LOG not set)');
  }

  section('auth: change your own email');
  if (process.env.APP_LOG) {
    const oldEmail = `e2e_change_${stamp}@example.com`;
    const takenEmail = `e2e_change_taken_${stamp}@example.com`;
    const newEmail = `e2e_change_new_${stamp}@example.com`;
    await req('POST', '/v1/auth/register', { body: { email: oldEmail, password: PASS, name: 'E2E Change' } });
    markVerified(oldEmail); // this flow logs in as the user
    r = await req('POST', '/v1/auth/login', { body: { email: oldEmail, password: PASS } });
    const changer = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token, password: PASS };
    r = await req('POST', '/v1/auth/change-email', { token: changer.access, body: { email: takenEmail } });
    check(r.status === 403 && r.json?.error === 'sudo_required', `POST /v1/auth/change-email without sudo -> 403 sudo_required`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/change-email', { session: changer, body: { email: oldEmail.toUpperCase() } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'email' && r.json.errors[0].rule === 'not_current',
      `the current email (other case) -> 400 {field: email, rule: not_current}`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/change-email', { session: changer, body: { email: userEmail } });
    check(r.status === 409, `an email another user has -> 409`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/change-email', { session: changer, body: { email: longEmail } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'email' && r.json.errors[0].rule === 'max',
      `a 113-character email -> 400 {field: email, rule: max}, not a 202 whose link cannot be stored`, { status: r.status, json: r.json });

    r = await req('POST', '/v1/auth/change-email', { session: changer, body: { email: takenEmail } });
    const firstLink = await mailedToken(takenEmail, '/confirm-email');
    check(r.status === 202 && !!firstLink, `with sudo, POST /v1/auth/change-email -> 202 and a link to the new address`, { status: r.status, json: r.json, firstLink });
    const notice = await mailedLine(oldEmail, 'being changed');
    check(!!notice && notice.includes('e***@example.com') && !notice.includes(takenEmail),
      `a notice to the old address names the new one masked`, notice);
    // someone takes the new address before the link is opened (own IP, for the rate limit)
    await req('POST', '/v1/auth/register', { body: { email: takenEmail, password: PASS, name: 'E2E Taker' }, ip: '203.0.113.2' });
    r = await req('POST', '/v1/auth/confirm-email', { body: { token: firstLink } });
    check(r.status === 409, `the new address taken before its link is opened: POST /v1/auth/confirm-email -> 409`, { status: r.status, json: r.json });

    backdateLinks(takenEmail);
    r = await req('POST', '/v1/auth/change-email', { session: changer, body: { email: newEmail } });
    const link = await mailedToken(newEmail, '/confirm-email');
    check(r.status === 202 && !!link, `a minute later, a change to another address -> 202 and its link`, { status: r.status, json: r.json, link });
    r = await req('POST', '/v1/auth/confirm-email', { body: { token: link } });
    check(r.status === 200, `POST /v1/auth/confirm-email -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/confirm-email', { body: { token: link } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the same link again -> 400 invalid_token (single use)`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/confirm-email', { body: { token: firstLink } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the link of the earlier change -> 400 invalid_token`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/auth/me', { token: changer.access });
    check(r.status === 200 && r.json?.data?.email === newEmail && !!r.json.data.email_verified_at,
      `the session keeps working and shows the new, verified email`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: newEmail, password: PASS } });
    check(r.status === 200, `login with the new email -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: oldEmail, password: PASS } });
    check(r.status === 401, `login with the old email -> 401`, { status: r.status, json: r.json });

    // a change link dies with the session that asked for it (own IP, for the rate limit)
    r = await req('POST', '/v1/auth/login', { body: { email: newEmail, password: PASS, device_name: 'e2e-change-2' }, ip: '203.0.113.3' });
    const asker = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token, password: PASS };
    const lostEmail = `e2e_change_lost_${stamp}@example.com`;
    backdateLinks(newEmail);
    r = await req('POST', '/v1/auth/change-email', { session: asker, body: { email: lostEmail } });
    const lostLink = await mailedToken(lostEmail, '/confirm-email');
    const askerSession = asker.access ? claimsOf(asker.access).sid : undefined;
    const revoked = await req('DELETE', `/v1/auth/devices/${askerSession}`, { session: changer });
    r = await req('POST', '/v1/auth/confirm-email', { body: { token: lostLink }, ip: '203.0.113.3' });
    check(!!lostLink && revoked.status === 200 && r.status === 400 && r.json?.error === 'invalid_token',
      `a change link whose session was revoked -> 400 invalid_token`, { lostLink, revoked: revoked.status, status: r.status, json: r.json });
  } else {
    console.log('  (skipped: APP_LOG not set, the links cannot be read)');
  }

  section('sudo: password confirmation for sensitive actions');
  if (canAdmin && admin.access) {
    r = await req('POST', '/v1/auth/login', { body: { email: adminEmail, password: PASS, device_name: 'e2e-sudo' } });
    const sudoSess = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token };
    check(!('sudo_exp' in claimsOf(sudoSess.access)) && /^[0-9a-f-]{36}$/.test(claimsOf(sudoSess.access).sid ?? ''),
      `a fresh access token carries its session (sid) and no sudo`, claimsOf(sudoSess.access));
    r = await req('POST', '/v1/auth/groups', { token: sudoSess.access, body: { name: `e2e_sudo_${stamp}` } });
    check(r.status === 403 && r.json?.error === 'sudo_required', `admin POST /v1/auth/groups without sudo -> 403 sudo_required`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/groups', { session: user, body: { name: `e2e_sudo_${stamp}` } });
    check(r.status === 403 && r.json?.error === 'Forbidden', `a user without the node is refused before sudo -> 403 Forbidden`, { status: r.status, json: r.json });

    r = await req('POST', '/v1/auth/sudo', { token: sudoSess.access, body: { password: 'wrong-password' } });
    check(r.status === 401, `POST /v1/auth/sudo with a wrong password -> 401`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/sudo', { token: sudoSess.access, body: { password: PASS } });
    const sudoUntil = Date.parse(r.json?.data?.sudo_expires_at ?? '');
    const minutesLeft = (sudoUntil - Date.now()) / 60000;
    check(r.status === 200 && !!r.json?.data?.access_token && minutesLeft > 14 && minutesLeft <= 15,
      `POST /v1/auth/sudo -> new access token, sudo for 15 minutes`, { status: r.status, json: r.json, minutesLeft });
    sudoSess.access = r.json?.data?.access_token;
    check(claimsOf(sudoSess.access).sudo_exp === Math.floor(sudoUntil / 1000), `the new token carries sudo_exp`, claimsOf(sudoSess.access));

    r = await req('POST', '/v1/auth/groups', { token: sudoSess.access, body: { name: `e2e_sudo_${stamp}` } });
    const sudoGroup = r.json?.data?.id;
    check(r.status === 201, `with sudo, POST /v1/auth/groups -> 201`, { status: r.status, json: r.json });

    // a refresh (e.g. after permissions_changed) keeps the session's sudo
    r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: sudoSess.refresh } });
    sudoSess.access = r.json?.data?.access_token;
    sudoSess.refresh = r.json?.data?.refresh_token;
    r = await req('PUT', `/v1/auth/groups/${sudoGroup}`, { token: sudoSess.access, body: { name: `e2e_sudo_${stamp}`, description: 'renamed' } });
    check(r.status === 200, `after a refresh, sudo still covers PUT /v1/auth/groups/:id -> 200`, { status: r.status, json: r.json });

    // a session that has logged out cannot start sudo
    await req('POST', '/v1/auth/logout', { body: { refresh_token: sudoSess.refresh } });
    r = await req('POST', '/v1/auth/sudo', { token: sudoSess.access, body: { password: PASS } });
    check(r.status === 401 && r.json?.error === 'Session ended', `POST /v1/auth/sudo after logout -> 401 Session ended`, { status: r.status, json: r.json });
    await req('DELETE', `/v1/auth/groups/${sudoGroup}`, { session: admin });
  } else {
    console.log('  (skipped: no admin token)');
  }

  section('sudo: lockout after 5 wrong passwords');
  const sudoLockEmail = `e2e_sudolock_${stamp}@example.com`;
  await req('POST', '/v1/auth/register', { body: { email: sudoLockEmail, password: PASS, name: 'E2E Sudo Lock' } });
  markVerified(sudoLockEmail); // this flow logs in as the user
  r = await req('POST', '/v1/auth/login', { body: { email: sudoLockEmail, password: PASS } });
  const sudoLock = { access: r.json?.data?.access_token };
  const wrongSudo = [];
  for (let i = 0; i < 4; i++) {
    r = await req('POST', '/v1/auth/sudo', { token: sudoLock.access, body: { password: 'wrong-password' } });
    wrongSudo.push(r.status);
  }
  // a wrong current password on change-password counts toward the same lock
  r = await req('PUT', '/v1/auth/change-password', { token: sudoLock.access, body: { old_password: 'wrong-password', new_password: PASS + 'L1' } });
  wrongSudo.push(r.status);
  check(wrongSudo.every((s) => s === 401), `4 wrong sudo passwords and 1 wrong change-password -> 401 each`, wrongSudo);
  r = await req('POST', '/v1/auth/sudo', { token: sudoLock.access, body: { password: PASS } });
  const sudoRetryAfter = r.headers?.get('retry-after');
  check(r.status === 429 && r.json?.error === 'sudo_locked' && /^\d+$/.test(sudoRetryAfter ?? '') && Number(sudoRetryAfter) > 0 && Number(sudoRetryAfter) <= 900,
    `then the right sudo password -> 429 sudo_locked, Retry-After 1..900 seconds`, { status: r.status, json: r.json, retryAfter: sudoRetryAfter });
  r = await req('PUT', '/v1/auth/change-password', { token: sudoLock.access, body: { old_password: PASS, new_password: PASS + 'L1' } });
  check(r.status === 429 && r.json?.error === 'sudo_locked', `change-password during the sudo lock -> 429 sudo_locked`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/login', { body: { email: sudoLockEmail, password: PASS } });
  check(r.status === 200, `login with the unchanged password still works during the sudo lock -> 200`, { status: r.status, json: r.json });
  r = await req('GET', '/v1/auth/me', { token: sudoLock.access });
  check(r.status === 200, `the session keeps working during the sudo lock -> 200`, { status: r.status, json: r.json });
  if (canAdmin && admin.access) {
    r = await req('DELETE', `/v1/auth/users/${r.json?.data?.id}/lockout`, { session: admin });
    const unlocked = r.status;
    r = await req('POST', '/v1/auth/sudo', { token: sudoLock.access, body: { password: PASS } });
    check(unlocked === 200 && r.status === 200, `after an admin unlock, sudo with the right password -> 200`, { unlock: unlocked, status: r.status, json: r.json });
  }

  section('permissions: catalog, groups, inheritance, deny (admin)');
  if (canAdmin && admin.access) {
    r = await req('GET', '/v1/auth/permissions', { session: user });
    check(r.status === 403, `user GET /v1/auth/permissions -> 403`, r.status);
    r = await req('GET', '/v1/auth/permissions', { session: admin });
    const nodeNames = (r.json?.data ?? []).map((n) => n.name);
    check(r.status === 200 && nodeNames.includes('template.template.delete') && nodeNames.includes('auth.group.read') && r.json.data.every((n) => n.description),
      `GET /v1/auth/permissions -> catalog with descriptions`, nodeNames);

    r = await req('GET', '/v1/auth/groups', { session: admin });
    const byName = Object.fromEntries((r.json?.data ?? []).map((g) => [g.name, g]));
    const adminGroup = byName.admin, defaultGroup = byName.default;
    check(r.status === 200 && adminGroup?.permissions?.[0]?.node === '*' && defaultGroup?.permissions?.length === 3,
      `GET /v1/auth/groups -> built-in admin (*) and default`, r.json?.data);

    r = await req('DELETE', `/v1/auth/groups/${defaultGroup?.id}`, { session: admin });
    check(r.status === 409, `DELETE the built-in default group -> 409`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${adminGroup?.id}`, { session: admin, body: { name: 'root' } });
    check(r.status === 409, `rename the built-in admin group -> 409`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${adminGroup?.id}/permissions`, { session: admin, body: { permissions: [] } });
    check(r.status === 409, `change the admin group's nodes -> 409`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${adminGroup?.id}/parents`, { session: admin, body: { parent_ids: [defaultGroup?.id] } });
    check(r.status === 409, `give the admin group a parent -> 409`, { status: r.status, json: r.json });

    // template editors who may not delete
    r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: `e2e_editors_${stamp}`, description: 'E2E editors' } });
    const editors = r.json?.data;
    check(r.status === 201 && isUUIDv7(editors?.id) && editors.permissions.length === 0 && editors.parent_ids.length === 0,
      `POST /v1/auth/groups -> 201, empty group with a UUIDv7 id`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: editors?.name } });
    check(r.status === 409, `POST /v1/auth/groups with a used name -> 409`, r.status);

    r = await req('PUT', `/v1/auth/groups/${editors?.id}/permissions`, { session: admin, body: { permissions: [{ node: 'template.templat.read', value: true }, { node: 'billing.*', value: true }] } });
    check(r.status === 400 && r.json?.errors?.length === 2 && r.json.errors[0].field === 'permissions[0].node' && r.json.errors[0].rule === 'permission_node' && r.json.errors[1].field === 'permissions[1].node',
      `unknown node and a wildcard that matches nothing -> 400 {rule: permission_node}`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${editors?.id}/permissions`, { session: admin, body: {} });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'permissions' && r.json.errors[0].rule === 'required',
      `PUT /v1/auth/groups/:id/permissions without permissions -> 400 {field: permissions, rule: required}`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${editors?.id}/permissions`, { session: admin, body: { permissions: [{ node: 'template.*', value: true }, { node: 'template.template.delete', value: false }] } });
    check(r.status === 200 && r.json?.data?.permissions?.length === 2, `PUT /v1/auth/groups/:id/permissions -> template.* with a delete deny`, { status: r.status, json: r.json });

    // the user joins: the old token is outdated and a refresh brings the new nodes
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { group_ids: [defaultGroup?.id, editors?.id] } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'groups' && r.json.errors[0].rule === 'required',
      `PUT /v1/auth/users/:id/groups with the old {group_ids} body -> 400 {field: groups, rule: required}`, { status: r.status, json: r.json });
    const oldUserAccess = user.access;
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: editors?.id }] } });
    check(r.status === 200 && r.json?.data?.effective?.includes('template.template.create') && !r.json.data.effective.includes('template.template.delete'),
      `PUT /v1/auth/users/:id/groups -> effective has template.* minus the deny`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/auth/me', { token: oldUserAccess });
    check(r.status === 401 && r.json?.error === 'permissions_changed', `user's token from before joining -> 401 permissions_changed`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/template', { session: user, body: { value: 'E2E by an editor' } });
    const editorTemplate = r.json?.data?.id;
    check(r.status === 201, `after refreshing, the editor POST /v1/template -> 201`, { status: r.status, json: r.json });
    r = await req('DELETE', `/v1/template/${editorTemplate}`, { session: user });
    check(r.status === 403, `editor DELETE /v1/template/:id -> 403 (denied in the group)`, r.status);

    // a node given to the user directly beats the group's deny
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: {} });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'permissions' && r.json.errors[0].rule === 'required',
      `PUT /v1/auth/users/:id/permissions without permissions -> 400 {field: permissions, rule: required}`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: { permissions: [{ node: 'template.template.delete', value: true }] } });
    check(r.status === 200 && r.json?.data?.effective?.includes('template.template.delete') && r.json.data.permissions?.[0]?.node === 'template.template.delete' && r.json.data.permissions[0].value === true,
      `PUT /v1/auth/users/:id/permissions -> allow beats the group's deny`, { status: r.status, json: r.json });
    r = await req('DELETE', `/v1/template/${editorTemplate}`, { session: user });
    check(r.status === 200, `now the editor DELETE /v1/template/:id -> 200`, r.status);

    // a node or a membership given until a time stops counting then, and is no longer listed
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: { permissions: [{ node: 'auth.group.read', value: true, expires_at: new Date(Date.now() - 60000).toISOString() }] } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'permissions[0].expires_at' && r.json.errors[0].rule === 'gt',
      `PUT /v1/auth/users/:id/permissions with expires_at in the past -> 400 {rule: gt}`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: editors?.id, expires_at: new Date(Date.now() - 60000).toISOString() }] } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'groups[1].expires_at' && r.json.errors[0].rule === 'gt',
      `PUT /v1/auth/users/:id/groups with expires_at in the past -> 400 {rule: gt}`, { status: r.status, json: r.json });
    // 8 seconds leave room for the requests before the checks (sudo included);
    // the checks then go by the expires_at the API stored.
    const until = new Date(Date.now() + 8000);
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: { permissions: [
      { node: 'auth.group.read', value: true, expires_at: until.toISOString() }, { node: 'template.template.delete', value: true },
    ] } });
    const expiringNode = r.json?.data?.permissions?.find((n) => n.node === 'auth.group.read');
    const permanentNode = r.json?.data?.permissions?.find((n) => n.node === 'template.template.delete');
    const expiresAt = Date.parse(expiringNode?.expires_at);
    check(r.status === 200 && expiresAt === until.getTime() && permanentNode?.expires_at === null && r.json.data.effective.includes('auth.group.read'),
      `PUT /v1/auth/users/:id/permissions with expires_at -> listed with it (null when permanent), effective`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: editors?.id, expires_at: until.toISOString() }] } });
    const expiringGroup = r.json?.data?.groups?.find((g) => g.id === editors?.id);
    const permanentGroup = r.json?.data?.groups?.find((g) => g.id === defaultGroup?.id);
    check(r.status === 200 && Date.parse(expiringGroup?.expires_at) === until.getTime() && permanentGroup?.expires_at === null && r.json.data.effective.includes('template.template.create'),
      `PUT /v1/auth/users/:id/groups with expires_at -> listed with it (null when permanent), effective`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/user?size=1000', { session: admin });
    const seedAdmin = (r.json?.data ?? []).find((u) => u.email === 'admin@example.com');
    r = await req('PUT', `/v1/auth/users/${seedAdmin?.id}/groups`, { session: admin, body: { groups: [{ id: adminGroup?.id, expires_at: until.toISOString() }] } });
    check(r.status === 200, `make the seeded admin an admin until the same time -> 200`, { status: r.status, json: r.json });
    // the user's refreshed access token ends with the grants (exp is in whole seconds, rounded down)
    r = await req('GET', '/v1/auth/permissions', { session: user });
    const checkedAt = Date.now();
    const cappedExp = claimsOf(user.access).exp;
    check(r.status === 200 && checkedAt < expiresAt && cappedExp <= expiresAt / 1000 && cappedExp > expiresAt / 1000 - 2,
      `before its expires_at, user GET /v1/auth/permissions -> 200, and the access token ends at it`,
      { status: r.status, exp: cappedExp, expires_at: expiringNode?.expires_at, checked_at: new Date(checkedAt).toISOString() });
    await new Promise((done) => setTimeout(done, expiresAt - Date.now() + 1000));
    r = await req('GET', `/v1/auth/users/${userId}/permissions`, { session: admin });
    check(r.status === 200 && r.json?.data?.permissions?.length === 1 && r.json.data.permissions[0].node === 'template.template.delete' && !r.json.data.effective.includes('auth.group.read'),
      `after its expires_at, the node is neither listed nor effective`, { status: r.status, json: r.json });
    check(r.json?.data?.groups?.length === 1 && r.json.data.groups[0].id === defaultGroup?.id && !r.json.data.effective.includes('template.template.create'),
      `after its expires_at, the membership is neither listed nor effective`, r.json?.data);
    r = await send('GET', '/v1/auth/permissions', { token: user.access });
    check(r.status === 401 && /expired/.test(r.json?.error), `after its expires_at, the access token that carried the node has expired -> 401`, { status: r.status, json: r.json });
    const expiredRefresh = await send('POST', '/v1/auth/refresh', { body: { refresh_token: user.refresh } });
    if (expiredRefresh.status === 200) {
      user.access = expiredRefresh.json.data.access_token;
      user.refresh = expiredRefresh.json.data.refresh_token;
    }
    r = await req('GET', '/v1/auth/permissions', { session: user });
    check(expiredRefresh.status === 200 && r.status === 403 && claimsOf(user.access).exp > Date.now() / 1000 + 60,
      `after a refresh, the node is gone -> 403, and the new token has the normal lifetime`, { refresh: expiredRefresh.status, status: r.status });
    // the lists still hold the expired rows; replacing them is no stale-list 409
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: { permissions: [{ node: 'template.template.delete', value: true }] } });
    const replacedNodes = r.status;
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }] } });
    check(replacedNodes === 200 && r.status === 200 && r.json?.data?.groups?.length === 1,
      `replace the user's nodes and groups right after some expired -> 200 (no false 409)`, { nodes: replacedNodes, groups: r.status, json: r.json });
    // the seeded admin's membership has expired, so it does not keep the admin group alive
    r = await req('PUT', `/v1/auth/users/${adminId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }] } });
    check(r.status === 409, `the only other admin membership has expired: the last permanent admin leaves -> 409`, { status: r.status, json: r.json });

    // a child group inherits its parent's nodes; cycles are refused
    r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: `e2e_leads_${stamp}` } });
    const leads = r.json?.data;
    r = await req('PUT', `/v1/auth/groups/${leads?.id}/parents`, { session: admin, body: {} });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'parent_ids' && r.json.errors[0].rule === 'required',
      `PUT /v1/auth/groups/:id/parents without parent_ids -> 400 {field: parent_ids, rule: required}`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${leads?.id}/parents`, { session: admin, body: { parent_ids: [editors?.id] } });
    check(r.status === 200 && r.json?.data?.parent_ids?.[0] === editors?.id, `PUT /v1/auth/groups/:id/parents -> 200`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/groups/${editors?.id}/parents`, { session: admin, body: { parent_ids: [leads?.id] } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'parent_ids' && r.json.errors[0].rule === 'acyclic',
      `parents that form a cycle -> 400 {field: parent_ids, rule: acyclic}`, { status: r.status, json: r.json });
    await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: admin, body: { permissions: [] } });
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: leads?.id }] } });
    check(r.status === 200 && r.json?.data?.effective?.includes('template.template.update') && !r.json.data.effective.includes('template.template.delete'),
      `member of the child group inherits the parent's nodes and deny`, { status: r.status, json: r.json });

    r = await req('GET', `/v1/auth/users/${userId}/permissions`, { session: admin });
    check(r.status === 200 && r.json?.data?.groups?.map((g) => g.name).sort().join() === ['default', leads?.name].sort().join() && r.json.data.permissions.length === 0,
      `GET /v1/auth/users/:id/permissions -> groups and own nodes`, r.json?.data);
    r = await req('GET', `/v1/auth/users/${userId}/permissions`, { session: user });
    check(r.status === 403, `user GET /v1/auth/users/:id/permissions -> 403`, r.status);

    // inheritance chains are limited to 16 groups
    const chain = [];
    for (let i = 0; i < 17; i++) {
      r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: `e2e_chain_${stamp}_${i}` } });
      chain.push(r.json?.data?.id);
    }
    for (let i = 1; i < 16; i++) await req('PUT', `/v1/auth/groups/${chain[i]}/parents`, { session: admin, body: { parent_ids: [chain[i - 1]] } });
    r = await req('PUT', `/v1/auth/groups/${chain[16]}/parents`, { session: admin, body: { parent_ids: [chain[15]] } });
    check(r.status === 400 && r.json?.errors?.[0]?.rule === 'max_depth' && r.json.errors[0].param === '16',
      `a chain of 17 groups -> 400 {rule: max_depth, param: 16}`, { status: r.status, json: r.json });
    for (const id of chain) await req('DELETE', `/v1/auth/groups/${id}`, { session: admin });

    // deleting a group takes its nodes from the members
    r = await req('DELETE', `/v1/auth/groups/${leads?.id}`, { session: admin });
    check(r.status === 200, `DELETE /v1/auth/groups/:id -> 200`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/auth/me', { session: user });
    check(r.status === 200 && !r.json?.data?.permissions?.includes('template.template.update'), `after the group is deleted, its nodes are gone`, r.json?.data?.permissions);
    await req('DELETE', `/v1/auth/groups/${editors?.id}`, { session: admin });

    // the admin group always keeps a member (the seeded admin's admin membership has expired above)
    r = await req('PUT', `/v1/auth/users/${seedAdmin?.id}/groups`, { session: admin, body: { groups: [] } });
    check(r.status === 200, `replace the seeded admin's groups (their admin membership has expired) with none -> 200`, { status: r.status, json: r.json });
    const inAnHour = new Date(Date.now() + 3600000).toISOString();
    r = await req('PUT', `/v1/auth/users/${seedAdmin?.id}/groups`, { session: admin, body: { groups: [{ id: adminGroup?.id, expires_at: inAnHour }] } });
    check(r.status === 200 && Date.parse(r.json?.data?.groups?.[0]?.expires_at) === Date.parse(inAnHour), `make the seeded admin an admin for an hour -> 200`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${adminId}/groups`, { session: admin, body: { groups: [{ id: adminGroup?.id, expires_at: inAnHour }] } });
    check(r.status === 409, `the last permanent admin gives their membership an expiry -> 409 (one that expires does not count)`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${adminId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }] } });
    check(r.status === 409, `remove the last admin from the admin group -> 409`, { status: r.status, json: r.json });
    r = await req('DELETE', `/v1/user/${adminId}`, { session: admin });
    check(r.status === 409, `delete the last admin -> 409`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${seedAdmin?.id}/groups`, { session: admin, body: { groups: [{ id: adminGroup?.id }] } });
    check(r.status === 200, `put the seeded admin back -> 200`, r.status);

    // delegation: an HR group may manage users, but not beyond its own permissions
    r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: `e2e_hr_${stamp}` } });
    const hr = r.json?.data;
    await req('PUT', `/v1/auth/groups/${hr?.id}/permissions`, { session: admin, body: { permissions: [
      { node: 'auth.user.read', value: true }, { node: 'auth.user.update', value: true },
      { node: 'user.user.read', value: true }, { node: 'user.user.update', value: true }, { node: 'template.*', value: true },
    ] } });
    r = await req('POST', '/v1/auth/groups', { session: admin, body: { name: `e2e_staff_${stamp}` } });
    const staff = r.json?.data;
    await req('PUT', `/v1/auth/groups/${staff?.id}/permissions`, { session: admin, body: { permissions: [{ node: 'template.template.update', value: true }] } });
    r = await req('POST', '/v1/user', { session: admin, body: { name: 'E2E Staffer', email: `e2e_staffer_${stamp}@example.com`, password: PASS } });
    const stafferId = r.json?.data?.id;
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: hr?.id }] } });
    check(r.status === 200, `put the user in the HR group -> 200`, { status: r.status, json: r.json });

    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: user, body: { groups: [{ id: defaultGroup?.id }, { id: hr?.id }, { id: adminGroup?.id }] } });
    check(r.status === 403 && r.json?.error === 'exceeds_own_permissions', `HR adds itself to the admin group -> 403 exceeds_own_permissions`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${userId}/permissions`, { session: user, body: { permissions: [{ node: 'master.master.create', value: true }] } });
    check(r.status === 403 && r.json?.error === 'exceeds_own_permissions' && /master\.master\.create/.test(r.json.message),
      `HR grants itself a node it lacks -> 403 naming the node`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/user/${adminId}`, { session: user, body: { name: 'Admin', email: adminEmail, password: PASS + 'Hijack1' } });
    check(r.status === 403 && r.json?.error === 'exceeds_own_permissions', `HR replaces the admin's password -> 403`, { status: r.status, json: r.json });

    r = await req('PUT', `/v1/auth/users/${stafferId}/groups`, { session: user, body: { groups: [{ id: defaultGroup?.id }, { id: staff?.id }] } });
    check(r.status === 200 && r.json?.data?.effective?.includes('template.template.update'), `HR puts a staffer in a group within its permissions -> 200`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/user/${stafferId}`, { session: user, body: { name: 'E2E Staffer', email: `e2e_staffer_${stamp}@example.com`, password: PASS + 'New1' } });
    check(r.status === 200, `HR replaces the staffer's password (the staffer has nothing HR lacks) -> 200`, { status: r.status, json: r.json });

    // no deny applies to an admin: HR denies the admin a node it holds itself, and the admin keeps it
    r = await req('PUT', `/v1/auth/users/${adminId}/permissions`, { session: user, body: { permissions: [{ node: 'auth.user.update', value: false }] } });
    check(r.status === 200 && r.json?.data?.effective?.includes('auth.user.update'), `HR denies the admin auth.user.update -> 200, but the admin keeps it`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${adminId}/permissions`, { session: admin, body: { permissions: [] } });
    check(r.status === 200 && r.json?.data?.permissions?.length === 0, `the admin removes the deny -> 200`, { status: r.status, json: r.json });

    // a temporary admin gives access only until its own ends
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }, { id: hr?.id }, { id: adminGroup?.id, expires_at: inAnHour }] } });
    check(r.status === 200, `make the HR user an admin for an hour -> 200`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${userId}/groups`, { session: user, body: { groups: [{ id: defaultGroup?.id }, { id: hr?.id }, { id: adminGroup?.id }] } });
    check(r.status === 403 && r.json?.error === 'exceeds_own_permissions', `the temporary admin makes itself an admin for good -> 403 exceeds_own_permissions`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${stafferId}/groups`, { session: user, body: { groups: [{ id: defaultGroup?.id }, { id: adminGroup?.id }] } });
    check(r.status === 403 && r.json?.error === 'exceeds_own_permissions', `the temporary admin makes a staffer an admin for good -> 403`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/auth/users/${stafferId}/groups`, { session: user, body: { groups: [{ id: defaultGroup?.id }, { id: adminGroup?.id, expires_at: inAnHour }] } });
    check(r.status === 200, `the temporary admin makes a staffer an admin until its own expiry -> 200`, { status: r.status, json: r.json });

    await req('PUT', `/v1/auth/users/${userId}/groups`, { session: admin, body: { groups: [{ id: defaultGroup?.id }] } });
    await req('DELETE', `/v1/user/${stafferId}`, { session: admin });
    await req('DELETE', `/v1/auth/groups/${hr?.id}`, { session: admin });
    await req('DELETE', `/v1/auth/groups/${staff?.id}`, { session: admin });
  } else {
    console.log('  (skipped: no admin token)');
  }

  section('master CRUD (admin)');
  if (canAdmin && admin.access) {
    r = await req('POST', '/v1/master/agency', { session: admin, body: { value: 'E2E Agency' } });
    const mid = r.json?.data?.id;
    check(r.status === 201 && !!mid, `POST /v1/master/agency -> 201 + ID`, { status: r.status, json: r.json });
    check(r.json?.data?.category === 'agency', `created master Category == agency`, r.json?.data);

    r = await req('GET', '/v1/master/agency', { session: admin });
    check(r.status === 200 && Array.isArray(r.json?.data) && r.json.data.some(m => m.id === mid),
      `GET /v1/master/agency -> list contains new item`, { status: r.status });

    r = await req('GET', `/v1/master/agency/${mid}`, { session: admin });
    check(r.status === 200 && r.json?.data?.id === mid, `GET /v1/master/agency/:id -> same ID`, { status: r.status });

    r = await req('PUT', `/v1/master/room/${mid}`, { session: admin, body: { value: 'Wrong category' } });
    check(r.status === 404 && r.json?.message === 'room not found',
      `PUT /v1/master/room/:id for an agency -> 404 "room not found" (the category must match)`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/master/agency/${mid}`, { session: admin, body: { value: 'E2E Agency Renamed' } });
    check(r.status === 200 && r.json?.data?.value === 'E2E Agency Renamed', `PUT /v1/master/:category/:id -> updated Value`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/master/agency', { session: admin, body: { value: 'v'.repeat(101) } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'value' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '100',
      `POST /v1/master/agency with a 101-character value -> 400 {field: value, rule: max, param: 100}, not 500`, { status: r.status, json: r.json });

    r = await req('DELETE', `/v1/master/room/${mid}`, { session: admin });
    check(r.status === 404, `DELETE /v1/master/room/:id for an agency -> 404`, r.status);
    r = await req('DELETE', `/v1/master/agency/${mid}`, { session: admin });
    check(r.status === 200, `DELETE /v1/master/:category/:id -> 200`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: no admin token)');
  }

  section('template CRUD (admin)');
  if (canAdmin && admin.access) {
    r = await req('POST', '/v1/template', { session: admin, body: { value: 'E2E Template' } });
    const tid = r.json?.data?.id;
    check(r.status === 201 && !!tid, `POST /v1/template -> 201 + ID`, { status: r.status, json: r.json });
    check(isUUIDv7(tid), `new template id is a UUIDv7`, tid);
    check(nonSnakeKey(r.json) === null && !('deleted_at' in (r.json?.data ?? {})) && 'created_at' in (r.json?.data ?? {}),
      `template JSON is snake_case, has created_at, hides deleted_at`, r.json);

    r = await req('GET', '/v1/template?page=1&size=10', { session: admin });
    check(r.status === 200 && Array.isArray(r.json?.data), `GET /v1/template -> paginated data[]`, { status: r.status });
    check(nonSnakeKey(r.json) === null, `template list (data + meta) is snake_case`, nonSnakeKey(r.json));
    // With size 1000, page 9223372036854776 is the last whose offset fits in 64 bits;
    // one more would wrap around to a negative offset and answer with the first page.
    r = await req('GET', '/v1/template?page=9223372036854776&size=1000', { session: admin });
    check(r.status === 200 && r.json?.data?.length === 0, `GET /v1/template on the largest page -> 200, empty`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/template?page=9223372036854777&size=1000', { session: admin });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'page' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '9223372036854776',
      `GET /v1/template on a page whose offset overflows -> 400 {field: page, rule: max, param: 9223372036854776}`, { status: r.status, json: r.json });
    r = await req('GET', '/v1/template?page=9223372036854775808', { session: admin });
    check(r.status === 400 && r.json?.message === 'Failed to parse query',
      `GET /v1/template on a page past 64 bits -> 400 "Failed to parse query"`, { status: r.status, json: r.json });

    // An unencoded "+07:00" arrives as " 07:00": the API must say so, not drop the filter.
    r = await req('GET', '/v1/template?filter_date_start=2026-10-31T00:00:00+07:00', { session: admin });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'filter_date_start' && r.json.errors[0].rule === 'datetime',
      `unparsable filter_date_start -> 400 {field: filter_date_start, rule: datetime}`, { status: r.status, json: r.json });
    r = await req('GET', `/v1/template?filter_date_start=${encodeURIComponent('2026-10-31T00:00:00+07:00')}`, { session: admin });
    check(r.status === 200 && r.json?.data?.some((t) => t.id === tid), `encoded filter_date_start -> 200, includes the new template`, { status: r.status });

    r = await req('GET', `/v1/template/${tid}`, { session: admin });
    check(r.status === 200 && r.json?.data?.id === tid, `GET /v1/template/:id -> same ID`, { status: r.status });

    r = await req('PUT', `/v1/template/${tid}`, { session: admin, body: { value: 'E2E Template Renamed' } });
    check(r.status === 200 && r.json?.data?.value === 'E2E Template Renamed', `PUT /v1/template/:id -> updated Value`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/template/${tid}`, { session: admin, body: { value: 'v'.repeat(100) } });
    check(r.status === 200 && r.json?.data?.value?.length === 100, `PUT /v1/template/:id with 100 characters, the column's size -> 200`, { status: r.status, json: r.json });
    r = await req('PUT', `/v1/template/${tid}`, { session: admin, body: { value: 'v'.repeat(101) } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'value' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '100',
      `PUT /v1/template/:id with 101 characters -> 400 {field: value, rule: max, param: 100}, not 500`, { status: r.status, json: r.json });

    r = await req('DELETE', `/v1/template/${tid}`, { session: admin });
    check(r.status === 200, `DELETE /v1/template/:id -> 200`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: no admin token)');
  }

  // The body is checked before anything else, so these hold whether or not
  // S3_ENDPOINT is set (without it, a valid body is answered 503).
  section('uploads: text longer than its column');
  r = await req('POST', '/v1/uploads', { session: user, body: { filename: 'a.png', content_type: `image/png; name=${'a'.repeat(250)}`, purpose: 'image', size: 1 } });
  check(r.status === 400 && r.json?.errors?.[0]?.field === 'content_type' && r.json.errors[0].rule === 'max' && r.json.errors[0].param === '255',
    `POST /v1/uploads with a 265-character content_type -> 400 {field: content_type, rule: max, param: 255}`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/uploads', { session: user, body: { filename: `${'é'.repeat(128)}.png`, content_type: 'image/png', purpose: 'image', size: 1 } });
  check(r.status === 400 && r.json?.errors?.[0]?.field === 'filename' && r.json.errors[0].rule === 'maxbytes' && r.json.errors[0].param === '255',
    `POST /v1/uploads with a 260-byte filename -> 400 {field: filename, rule: maxbytes, param: 255}`, { status: r.status, json: r.json });

  // run-local.sh leaves Centrifugo unconfigured, so the realtime endpoints are off.
  section('realtime (Centrifugo not configured)');
  r = await req('GET', '/v1/realtime/connection-token');
  check(r.status === 401, `GET /v1/realtime/connection-token without token -> 401`, r.status);
  r = await req('GET', '/v1/realtime/connection-token', { session: user });
  check(r.status === 503, `GET /v1/realtime/connection-token -> 503`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/realtime/subscription-token', { session: user, body: { channel: 'template:changes' } });
  check(r.status === 503, `POST /v1/realtime/subscription-token -> 503`, { status: r.status, json: r.json });

  section('auth: change-password + logout (session revocation)');
  const PASS2 = PASS + 'X9';
  r = await req('PUT', '/v1/auth/change-password', { session: user, body: { old_password: PASS, new_password: PASS2 } });
  check(r.status === 200, `PUT /v1/auth/change-password -> 200`, { status: r.status, json: r.json });

  // without ?logout=true the other sessions stay alive
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: user.refresh } });
  check(r.status === 200, `refresh after change-password without logout -> 200 (sessions kept)`, r.status);
  if (r.json?.data?.refresh_token) { user.refresh = r.json.data.refresh_token; user.access = r.json.data.access_token; }

  r = await req('POST', '/v1/auth/logout', { body: { refresh_token: user.refresh } });
  check(r.status === 200, `POST /v1/auth/logout -> 200`, { status: r.status, json: r.json });

  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: user.refresh } });
  check(r.status === 401, `refresh after logout -> 401 (session revoked)`, { status: r.status });

  section('auth: devices + logout-all');
  const loginAs = async (deviceName, password) => {
    const res = await req('POST', '/v1/auth/login', { body: { email: userEmail, password, device_name: deviceName } });
    return { access: res.json?.data?.access_token, refresh: res.json?.data?.refresh_token };
  };
  const phone = await loginAs('e2e-phone', PASS2);
  const laptop = await loginAs('e2e-laptop', PASS2);
  r = await req('GET', '/v1/auth/devices', { token: phone.access });
  const laptopSession = r.json?.data?.find?.((d) => d.device_name === 'e2e-laptop');
  check(!!laptopSession, `GET /v1/auth/devices lists the laptop session`, r.json?.data);

  // any other logged-in user will do (no admin rights needed)
  r = await req('DELETE', `/v1/auth/devices/${laptopSession?.id}`, { session: admin });
  check(r.status === 404, `another user cannot revoke the session -> 404`, r.status);

  r = await req('DELETE', `/v1/auth/devices/${laptopSession?.id}`, { token: phone.access });
  check(r.status === 200, `DELETE /v1/auth/devices/:id (own) -> 200`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: laptop.refresh } });
  check(r.status === 401, `revoked device's refresh token -> 401`, r.status);
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: phone.refresh } });
  check(r.status === 200, `other device still refreshes -> 200`, r.status);
  phone.refresh = r.json?.data?.refresh_token;

  r = await req('POST', '/v1/auth/logout-all', { token: phone.access });
  check(r.status === 403 && r.json?.error === 'sudo_required', `POST /v1/auth/logout-all without sudo -> 403 sudo_required`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/sudo', { token: phone.access, body: { password: PASS2 } });
  phone.access = r.json?.data?.access_token;
  r = await req('POST', '/v1/auth/logout-all', { token: phone.access });
  check(r.status === 200, `POST /v1/auth/logout-all with sudo -> 200`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: phone.refresh } });
  check(r.status === 401, `refresh after logout-all -> 401`, r.status);
  r = await req('POST', '/v1/auth/logout-all', { token: phone.access });
  check(r.status === 403 && r.json?.error === 'sudo_required',
    `the sudo of a session ended by logout-all ends with it: its still-valid token -> 403 sudo_required`, { status: r.status, json: r.json });

  section('auth: change-password?logout=true');
  const tablet = await loginAs('e2e-tablet', PASS2);
  r = await req('PUT', '/v1/auth/change-password?logout=true', { token: tablet.access, body: { old_password: PASS2, new_password: PASS2 + 'Z7' } });
  check(r.status === 200, `PUT /v1/auth/change-password?logout=true -> 200`, { status: r.status, json: r.json });
  r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: tablet.refresh } });
  check(r.status === 401, `refresh after change-password?logout=true -> 401 (all sessions revoked)`, r.status);

  section('auth: forgot and reset password');
  if (process.env.APP_LOG) {
    const NEWPASS = PASS + 'R5';
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: PASS, device_name: 'e2e-before-reset' } });
    const beforeReset = r.json?.data?.refresh_token;
    const accessBeforeReset = r.json?.data?.access_token;
    r = await req('POST', '/v1/auth/sudo', { token: accessBeforeReset, body: { password: PASS } });
    const sudoBeforeReset = r.json?.data?.access_token;
    r = await req('POST', '/v1/auth/forgot-password', { body: { email: verifyEmail } });
    const forgot = { status: r.status, json: r.json };
    const firstReset = await mailedToken(verifyEmail, '/reset-password');
    check(r.status === 202 && !!firstReset, `POST /v1/auth/forgot-password -> 202 and a reset link`, forgot);
    r = await req('POST', '/v1/auth/forgot-password', { body: { email: verifyEmail } });
    await new Promise((resolve) => setTimeout(resolve, 500));
    check(JSON.stringify({ status: r.status, json: r.json }) === JSON.stringify(forgot) && mailedTokens(verifyEmail, '/reset-password').length === 1,
      `asking again within a minute -> the same 202, but no new link`, { status: r.status, links: mailedTokens(verifyEmail, '/reset-password').length });
    backdateLinks(verifyEmail);
    await req('POST', '/v1/auth/forgot-password', { body: { email: verifyEmail } });
    const secondReset = await mailedToken(verifyEmail, '/reset-password', 2);
    check(!!secondReset && secondReset !== firstReset, `a minute later, asking again sends a new reset link`, secondReset);

    r = await req('POST', '/v1/auth/reset-password', { body: { token: firstReset, password: NEWPASS } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the older reset link stops working -> 400 invalid_token`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/reset-password', { body: { token: secondReset, password: 'short' } });
    check(r.status === 400 && r.json?.errors?.[0]?.field === 'password' && r.json.errors[0].rule === 'min',
      `a new password shorter than 8 -> 400 {field: password, rule: min}`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/reset-password', { body: { token: secondReset, password: NEWPASS } });
    check(r.status === 200, `POST /v1/auth/reset-password -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/reset-password', { body: { token: secondReset, password: NEWPASS + 'x' } });
    check(r.status === 400 && r.json?.error === 'invalid_token', `the same reset link again -> 400 (single use)`, { status: r.status, json: r.json });

    r = await req('POST', '/v1/auth/refresh', { body: { refresh_token: beforeReset } });
    check(!!beforeReset && r.status === 401, `a session from before the reset -> 401 (all sessions revoked)`, r.status);
    r = await req('GET', '/v1/auth/me', { token: accessBeforeReset });
    check(!!accessBeforeReset && r.status === 200,
      `an access token from before the reset works until it expires (no version bump) -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/change-email', { token: sudoBeforeReset, body: { email: `e2e_after_reset_${stamp}@example.com` } });
    check(!!sudoBeforeReset && r.status === 403 && r.json?.error === 'sudo_required',
      `but its sudo ended with the session: change-email with it -> 403 sudo_required`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: PASS } });
    check(r.status === 401, `login with the old password -> 401`, r.status);
    r = await req('POST', '/v1/auth/login', { body: { email: verifyEmail, password: NEWPASS } });
    check(r.status === 200 && !!r.json?.data?.access_token, `login with the new password -> 200`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: APP_LOG not set, the links cannot be read)');
  }

  section('auth: a reset link verifies the email, and expires');
  if (process.env.APP_LOG) {
    // expiredEmail registered above and never opened its verification link
    r = await req('POST', '/v1/auth/forgot-password', { body: { email: expiredEmail } });
    const forgot = { status: r.status, json: r.json };
    let token = await mailedToken(expiredEmail, '/reset-password');
    r = await req('POST', '/v1/auth/reset-password', { body: { token, password: 'p'.repeat(73) } });
    check(r.status === 400 && r.json?.errors?.[0]?.rule === 'maxbytes' && r.json.errors[0].param === '72',
      `a new password longer than 72 bytes -> 400 {rule: maxbytes, param: 72}, not 500`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/reset-password', { body: { token, password: PASS } });
    check(r.status === 200, `an unverified user resets the password -> 200`, { status: r.status, json: r.json });
    r = await req('POST', '/v1/auth/login', { body: { email: expiredEmail, password: PASS } });
    check(r.status === 200, `then login -> 200 (the reset marked the email verified)`, { status: r.status, json: r.json });

    backdateLinks(expiredEmail);
    await req('POST', '/v1/auth/forgot-password', { body: { email: expiredEmail } });
    token = await mailedToken(expiredEmail, '/reset-password', 2);
    runSQL(`UPDATE auth.email_tokens SET expires_at = now() - interval '1 second' WHERE email = '${expiredEmail}' AND purpose = 'reset';`);
    r = await req('POST', '/v1/auth/reset-password', { body: { token, password: PASS } });
    check(!!token && r.status === 400 && r.json?.error === 'invalid_token', `an expired reset link -> 400 invalid_token`, { status: r.status, json: r.json });

    r = await req('POST', '/v1/auth/forgot-password', { body: { email: `nobody_${stamp}@example.com` } });
    check(JSON.stringify({ status: r.status, json: r.json }) === JSON.stringify(forgot), `forgot-password for no account -> the same 202 body`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: APP_LOG not set, the links cannot be read)');
  }

  section('audit log');
  if (canAdmin && admin.access) {
    const auditEmail = `e2e_audit_${stamp}@example.com`;
    const ip = `198.51.100.${sectionNo}`;
    const agent = { 'User-Agent': 'e2e-audit-agent/1.0' };
    await req('POST', '/v1/auth/register', { body: { email: auditEmail, password: PASS, name: 'E2E Audit' } });
    markVerified(auditEmail);
    r = await req('POST', '/v1/auth/login', { body: { email: auditEmail, password: 'wrongpass123' }, headers: agent });
    const failedRequestId = r.headers?.get('x-request-id');
    check(r.status === 401, `a wrong password -> 401`, r.status);
    r = await req('POST', '/v1/auth/login', { body: { email: auditEmail, password: PASS, device_name: 'e2e-audit' }, headers: agent });
    const auditUser = { access: r.json?.data?.access_token, refresh: r.json?.data?.refresh_token, password: PASS };
    check(r.status === 200 && !!auditUser.access, `then the right password -> 200`, r.status);
    r = await req('GET', '/v1/auth/me', { session: auditUser });
    const auditId = r.json?.data?.id;

    r = await req('GET', `/v1/audit/logs?target_id=${auditId}`, { session: admin });
    const entries = r.json?.data ?? [];
    check(r.status === 200 && entries.map((e) => e.action).join() === 'auth.login,auth.login_failed,auth.register' && r.json?.meta?.total_count === 3,
      `admin GET /v1/audit/logs?target_id= -> login, failed login, register (newest first)`, { status: r.status, actions: entries.map((e) => e.action), meta: r.json?.meta });
    const failed = entries[1] ?? {};
    check(failed.actor_id === auditId && failed.details?.email === auditEmail && failed.details?.reason === 'wrong_password',
      `the failed login names the account and the email tried`, failed);
    check(failed.ip === ip && failed.user_agent === agent['User-Agent'] && !!failedRequestId && failed.request_id === failedRequestId,
      `the entry carries the client IP, user agent, and the request's X-Request-ID`, { failed, ip, failedRequestId });
    check(typeof entries[0]?.details?.session_id === 'string' && isUUIDv7(entries[0]?.id) && nonSnakeKey(r.json) === null,
      `the login carries its session; ids are UUIDv7, keys snake_case`, entries[0]);
    const raw = JSON.stringify(r.json);
    check(!raw.includes(PASS) && !raw.includes('wrongpass123') && !raw.includes(auditUser.refresh),
      `no password or refresh token in the entries`);

    r = await req('GET', `/v1/audit/logs?action=auth.login_failed&actor_id=${auditId}`, { session: admin });
    check(r.status === 200 && r.json?.meta?.total_count === 1 && r.json?.data?.[0]?.id === failed.id,
      `filter by action and actor_id -> only the failed login`, { status: r.status, meta: r.json?.meta });
    r = await req('GET', `/v1/audit/logs?action=auth.login_failed&filter_date_start=${encodeURIComponent(new Date(Date.now() + 60000).toISOString())}`, { session: admin });
    check(r.status === 200 && r.json?.meta?.total_count === 0, `filter_date_start in the future -> no entries`, { status: r.status, meta: r.json?.meta });
    r = await req('GET', '/v1/audit/logs?action=auth.login_failed&size=1', { session: admin });
    check(r.status === 200 && r.json?.data?.length === 1 && r.json?.meta?.total_count > 1, `size=1 -> one entry of several`, r.json?.meta);
    r = await req('GET', '/v1/audit/logs?actor_id=not-a-uuid', { session: admin });
    check(r.status === 400, `an actor_id that is not a UUID -> 400`, { status: r.status, json: r.json });

    // the admin actions of the sections above left their entries too
    const missing = [];
    for (const action of ['auth.login_locked', 'auth.unlocked', 'auth.sudo', 'auth.sudo_failed', 'auth.logout', 'auth.logout_all',
      'auth.device_revoked', 'auth.email_verified', 'auth.email_change_requested', 'auth.email_changed', 'auth.password_changed',
      'auth.password_reset', 'auth.group_created', 'auth.group_nodes_set', 'auth.user_groups_set', 'user.created', 'user.updated',
      'user.password_set', 'user.deleted']) {
      r = await req('GET', `/v1/audit/logs?action=${action}&size=1`, { session: admin });
      if (!(r.json?.meta?.total_count > 0)) missing.push(action);
    }
    check(missing.length === 0, `the earlier sections' events are in the log`, missing);
    r = await req('GET', '/v1/audit/logs?action=auth.unlocked', { session: admin });
    const unlocks = r.json?.data ?? [];
    check(unlocks.length > 0 && unlocks.every((e) => e.actor_id === adminId && !!e.target_id && e.target_id !== adminId),
      `an unlock names the admin as actor and the user as target`, unlocks);

    r = await req('GET', '/v1/audit/logs', { session: auditUser });
    check(r.status === 403, `a user without audit.log.read: GET /v1/audit/logs -> 403`, { status: r.status, json: r.json });
  } else {
    console.log('  (skipped: no admin token)');
  }

  section('rate limit: 20 concurrent logins from one IP');
  // a different email each, so only the per-IP limit can answer 429, not the lockout
  const burst = await Promise.all(Array.from({ length: 20 }, (_, i) =>
    req('POST', '/v1/auth/login', { body: { email: `e2e_burst_${i}_${stamp}@example.com`, password: 'wrongpass123' } })));
  const limited = burst.filter((x) => x.status === 429).length;
  check(limited === 10, `exactly 10 of 20 concurrent logins -> 429 (limit 10/min)`, burst.map((x) => x.status));

  // summary
  console.log(`\n\x1b[1mSummary:\x1b[0m ${pass} passed, ${fail} failed`);
  if (fail > 0) {
    console.log('Failed:');
    for (const f of failures) console.log(`  - ${f}`);
    process.exit(1);
  }
  console.log('\x1b[32mAll checks passed.\x1b[0m');
}

main().catch((e) => { console.error('Fatal:', e); process.exit(2); });
