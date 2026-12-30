#!/usr/bin/env node
// End-to-end test of the uploads flow against a real S3-compatible store, as a
// browser would run it: presigned PUTs and GETs carry an Origin header, so the
// bucket's CORS rules are checked too. CI runs it against the RustFS service of
// docker-compose.example.yml (see the storage job in .github/workflows/ci.yml).
//
//   S3_ENDPOINT=http://localhost:9000 S3_ACCESS_KEY=... S3_SECRET_KEY=... \
//     bash test/e2e/run-local.sh uploads-e2e.mjs
//
// Needs the API at BASE_URL with AUTH_ALLOW_REGISTER=true, and a bucket whose CORS
// rules allow ORIGIN (default http://localhost:5173). One check also needs psql access
// to the app's database (DB_* and PSQL, which run-local.sh sets); without it that
// check is skipped.

import { execFileSync } from 'node:child_process';

const BASE = (process.env.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const ORIGIN = process.env.ORIGIN || 'http://localhost:5173';
const MB = 1 << 20;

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

// sql runs one statement against the app's database. It returns false, with a
// warning, when psql cannot reach it.
function sql(statement) {
  try {
    execFileSync(process.env.PSQL || 'psql', [
      '-h', process.env.DB_HOST || '127.0.0.1', '-p', String(process.env.DB_PORT || 5432),
      '-U', process.env.DB_USER || 'postgres', '-d', process.env.DB_NAME || 'template_backend',
      '-v', 'ON_ERROR_STOP=1', '-c', statement,
    ], { env: { ...process.env, PGPASSWORD: process.env.DB_PASSWORD || 'postgres' }, stdio: 'pipe' });
    return true;
  } catch (e) {
    console.log(`  \x1b[33m!\x1b[0m skipped: psql failed: ${(e.stderr?.toString() || e.message || '').split('\n')[0]}`);
    return false;
  }
}

// A browser PUT to a presigned URL: same headers a frontend would send.
const put = (url, bytes, contentType) => fetch(url, {
  method: 'PUT',
  body: Buffer.alloc(bytes, 7),
  headers: { Origin: ORIGIN, ...(contentType ? { 'Content-Type': contentType } : {}) },
});
// What the browser checks before it lets the frontend read the response's ETag.
const corsOK = (res) => res.headers.get('access-control-allow-origin') === ORIGIN || res.headers.get('access-control-allow-origin') === '*';
const exposesETag = (res) => /(^|,\s*)etag(\s*,|$)/i.test(res.headers.get('access-control-expose-headers') || '');

async function main() {
  console.log(`Uploads E2E against ${BASE}, browser origin ${ORIGIN}`);
  const email = `uploads_${Date.now()}@example.com`;
  await api('POST', '/v1/auth/register', { email, password: 'password123', name: 'Uploads' });
  // Login refuses unverified users; api-e2e.mjs tests the email links, this test
  // confirms the email straight in the app's DB (run-local.sh exports PSQL and DB_*).
  execFileSync(process.env.PSQL || 'psql', [
    '-h', process.env.DB_HOST || '127.0.0.1', '-p', String(process.env.DB_PORT || 5432),
    '-U', process.env.DB_USER || 'postgres', '-d', process.env.DB_NAME || 'template_backend', '-v', 'ON_ERROR_STOP=1',
    '-c', `UPDATE "user".users SET email_verified_at = now() WHERE email = '${email}';`,
  ], { env: { ...process.env, PGPASSWORD: process.env.DB_PASSWORD || 'postgres' }, stdio: 'pipe' });
  const tok = (await api('POST', '/v1/auth/login', { email, password: 'password123' })).json?.data?.access_token;
  check(!!tok, 'register and log in');

  console.log('\nsingle PUT');
  let r = await api('POST', '/v1/uploads', { filename: 'pixel.png', content_type: 'image/png', purpose: 'image', size: 1000 }, tok);
  check(r.status === 201 && r.json?.data?.strategy === 'single', 'initiate 1000-byte image -> single PUT', { status: r.status, json: r.json });
  const single = r.json?.data;
  const preflight = await fetch(single.put_url, {
    method: 'OPTIONS',
    headers: { Origin: ORIGIN, 'Access-Control-Request-Method': 'PUT', 'Access-Control-Request-Headers': 'content-type' },
  });
  check(preflight.status === 200 && corsOK(preflight), 'CORS preflight for the presigned PUT -> allowed', { status: preflight.status, origin: preflight.headers.get('access-control-allow-origin') });
  let s3 = await put(single.put_url, 1000, 'image/png');
  check(s3.status === 200 && corsOK(s3) && exposesETag(s3) && !!s3.headers.get('etag'), 'PUT from the browser origin -> 200, CORS allows it and exposes ETag',
    { status: s3.status, origin: s3.headers.get('access-control-allow-origin'), expose: s3.headers.get('access-control-expose-headers') });
  r = await api('POST', `/v1/uploads/${single.id}/complete`, { parts: [] }, tok);
  check(r.status === 200 && r.json?.data?.status === 'completed', 'complete -> 200 completed', { status: r.status, json: r.json });

  r = await api('GET', `/v1/uploads/${single.id}`, null, tok);
  const download = r.json?.data?.download_url;
  check(r.status === 200 && !!download, 'GET /v1/uploads/:id -> presigned download URL', { status: r.status, json: r.json });
  s3 = await fetch(download, { headers: { Origin: ORIGIN } });
  const body = Buffer.from(await s3.arrayBuffer());
  check(s3.status === 200 && corsOK(s3) && body.length === 1000 && body.every((b) => b === 7), 'download from the browser origin -> the same 1000 bytes', { status: s3.status, length: body.length });

  r = await api('POST', '/v1/uploads', { filename: 'short.png', content_type: 'image/png', purpose: 'image', size: 1000 }, tok);
  const short = r.json?.data;
  s3 = await put(short.put_url, 500, 'image/png');
  console.log(`  i the store answered ${s3.status} to a 500-byte PUT signed for 1000 bytes (${s3.status >= 400 ? 'it enforces' : 'it does not enforce'} the signed Content-Length)`);
  r = await api('POST', `/v1/uploads/${short.id}/complete`, { parts: [] }, tok);
  check(r.status === 400, 'complete after a wrong-size upload -> 400', { status: r.status, json: r.json });

  r = await api('POST', '/v1/uploads', { filename: 'page.png', content_type: 'image/png', purpose: 'image', size: 1000 }, tok);
  const page = r.json?.data;
  s3 = await put(page.put_url, 1000, 'text/html');
  const storedAsHTML = s3.status < 400;
  console.log(`  i the store answered ${s3.status} to a text/html PUT signed for image/png (${storedAsHTML ? 'it does not enforce' : 'it enforces'} the signed Content-Type)`);
  if (storedAsHTML) {
    r = await api('POST', `/v1/uploads/${page.id}/complete`, { parts: [] }, tok);
    check(r.status === 400 && /content type "text\/html" is not allowed/.test(r.json?.error ?? ''),
      'complete after an image was stored as text/html -> 400 for the content type', { status: r.status, json: r.json });
    r = await api('GET', `/v1/uploads/${page.id}`, null, tok);
    check(r.json?.data?.file?.status === 'failed', 'the image stored as text/html is marked failed', { status: r.status, json: r.json });
  } else {
    console.log('  i skipped the content type checks: the store refused the PUT, so there is no object to check');
  }

  console.log('\nmultipart');
  const size = 20 * MB;
  r = await api('POST', '/v1/uploads', { filename: 'big.pdf', content_type: 'application/pdf', purpose: 'document', size }, tok);
  check(r.status === 201 && r.json?.data?.strategy === 'multipart', 'initiate 20 MB document -> multipart', { status: r.status, json: r.json });
  const multi = r.json?.data;
  r = await api('POST', `/v1/uploads/${multi.id}/sign`, { part_numbers: [1, 1, 1, 1] }, tok);
  check(r.status === 400, 'sign 4 part numbers for a 3-part upload -> 400', { status: r.status, json: r.json });
  r = await api('POST', `/v1/uploads/${multi.id}/sign`, { part_numbers: [1, 2, 3] }, tok);
  check(r.status === 200 && r.json?.data?.length === 3, 'sign parts 1-3 -> 200', { status: r.status, json: r.json });
  const sizes = [8 * MB, 8 * MB, 4 * MB];
  const parts = [];
  let partsReadable = true;
  for (let i = 0; i < 3; i++) {
    const res = await put(r.json.data[i].url, sizes[i]);
    partsReadable &&= res.status === 200 && corsOK(res) && exposesETag(res);
    parts.push({ part_number: r.json.data[i].part_number, etag: res.headers.get('etag') });
  }
  check(partsReadable && parts.every((p) => p.etag), 'upload 3 parts from the browser origin -> ETags the frontend can read', parts);
  r = await api('POST', `/v1/uploads/${multi.id}/complete`, { parts }, tok);
  check(r.status === 200 && r.json?.data?.status === 'completed' && r.json.data.size === size, 'complete multipart -> 200, size matches', { status: r.status, json: r.json });
  // An earlier complete assembled the object but failed before saving the record: put
  // the record back to pending and complete again. The store answers NoSuchUpload
  // (some answer 200 again) and the API goes on to check the object.
  if (sql(`UPDATE uploads.files SET status = 'pending' WHERE id = '${multi.id}'`)) {
    r = await api('POST', `/v1/uploads/${multi.id}/complete`, { parts }, tok);
    check(r.status === 200 && r.json?.data?.status === 'completed', 'complete again after the store already assembled the object -> 200 completed', { status: r.status, json: r.json });
  }
  r = await api('POST', `/v1/uploads/${multi.id}/complete`, { parts }, tok);
  check(r.status === 409, 'complete a completed upload -> 409', { status: r.status, json: r.json });

  r = await api('DELETE', `/v1/uploads/${multi.id}`, null, tok);
  check(r.status === 200, 'DELETE /v1/uploads/:id -> 200', { status: r.status, json: r.json });
  r = await api('GET', `/v1/uploads/${multi.id}`, null, tok);
  check(r.status === 404, 'deleted upload -> 404', r.status);

  console.log(`\n\x1b[1mSummary:\x1b[0m ${pass} passed, ${fail} failed`);
  if (fail) {
    for (const f of failures) console.log(`  - ${f}`);
    process.exit(1);
  }
}

main().catch((e) => { console.error('Fatal:', e); process.exit(2); });
