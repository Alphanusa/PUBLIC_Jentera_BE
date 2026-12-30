#!/usr/bin/env node
// End-to-end test of email through a real SMTP server (MAIL_PROVIDER=smtp): the
// verification and password reset emails reach Mailpit, have a text and an HTML
// version, and their links work.
//
//   MAIL_PROVIDER=smtp SMTP_HOST=localhost SMTP_PORT=1025 SMTP_USERNAME=... \
//   SMTP_PASSWORD=... MAIL_FROM=... bash test/e2e/run-local.sh smtp-e2e.mjs
//
// Needs the API at BASE_URL with MAIL_PROVIDER=smtp and AUTH_ALLOW_REGISTER=true,
// sending to the Mailpit whose API is at MAILPIT_URL (default
// http://127.0.0.1:8025). CI runs Mailpit with STARTTLS and login required, so a
// delivered email also shows that the API encrypted the connection and logged in.

const BASE = (process.env.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const MAILPIT = (process.env.MAILPIT_URL || 'http://127.0.0.1:8025').replace(/\/$/, '');
const FROM = (process.env.MAIL_FROM || '').match(/<([^>]+)>/)?.[1] || process.env.MAIL_FROM;
const PASS = 'E2ePassw0rd!';
const NEW_PASS = 'E2eNewPassw0rd!';
const stamp = Date.now();

let pass = 0, fail = 0;
const failures = [];
function check(cond, label, detail) {
  if (cond) { pass++; console.log(`  \x1b[32m✓\x1b[0m ${label}`); return; }
  fail++; failures.push(label);
  console.log(`  \x1b[31m✗\x1b[0m ${label}`);
  if (detail !== undefined) console.log(`      → ${JSON.stringify(detail)}`);
}

async function api(method, path, body) {
  const headers = {};
  if (body) headers['Content-Type'] = 'application/json';
  const res = await fetch(BASE + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  const text = await res.text();
  let json = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = { raw: text }; }
  return { status: res.status, json };
}

// Waits up to 10 seconds for an email to `to` whose text links to path (such as
// /verify-email) and returns it as Mailpit gives it, with the link's token.
async function mailed(to, path) {
  for (let i = 0; i < 100; i++) {
    const res = await fetch(`${MAILPIT}/api/v1/search?query=${encodeURIComponent(`to:"${to}"`)}`);
    for (const { ID } of (await res.json()).messages || []) {
      const message = await (await fetch(`${MAILPIT}/api/v1/message/${ID}`)).json();
      const token = message.Text?.match(new RegExp(`${path}\\?token=([A-Za-z0-9_-]+)`))?.[1];
      if (token) return { message, token };
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  return {};
}

// Checks what every email must have: the sender, a subject, and the link in both versions.
function checkEmail(kind, message, token) {
  check(message.From?.Address === FROM && !!message.Subject,
    `${kind}: from MAIL_FROM, with a subject`, { from: message.From, subject: message.Subject });
  check(message.Text?.includes(token) && message.HTML?.includes(token),
    `${kind}: the link is in the text and the HTML version`, { text: message.Text, html: message.HTML });
}

async function main() {
  console.log(`E2E through SMTP against ${BASE}, reading mail from ${MAILPIT}`);
  const email = `e2e_smtp_${stamp}@example.com`;

  console.log('\n\x1b[1mverification email\x1b[0m');
  let r = await api('POST', '/v1/auth/register', { email, password: PASS, name: 'E2E SMTP' });
  check(r.status === 201, `POST /v1/auth/register -> 201`, r);
  const verify = await mailed(email, '/verify-email');
  check(!!verify.token, `the verification email reaches the SMTP server`);
  if (verify.message) checkEmail('verification', verify.message, verify.token);
  r = await api('POST', '/v1/auth/verify-email', { token: verify.token });
  check(r.status === 200, `the emailed link verifies the address -> 200`, r);
  r = await api('POST', '/v1/auth/login', { email, password: PASS });
  check(r.status === 200, `login after verifying -> 200`, r);

  console.log('\n\x1b[1mpassword reset email\x1b[0m');
  r = await api('POST', '/v1/auth/forgot-password', { email });
  check(r.status === 202, `POST /v1/auth/forgot-password -> 202`, r);
  const reset = await mailed(email, '/reset-password');
  check(!!reset.token, `the reset email reaches the SMTP server`);
  if (reset.message) checkEmail('reset', reset.message, reset.token);
  r = await api('POST', '/v1/auth/reset-password', { token: reset.token, password: NEW_PASS });
  check(r.status === 200, `the emailed link resets the password -> 200`, r);
  r = await api('POST', '/v1/auth/login', { email, password: NEW_PASS });
  check(r.status === 200, `login with the new password -> 200`, r);

  console.log(`\n${pass} passed, ${fail} failed`);
  if (fail) {
    for (const f of failures) console.log(`  - ${f}`);
    process.exit(1);
  }
}

main().catch((err) => { console.error(err); process.exit(1); });
