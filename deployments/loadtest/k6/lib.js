// Shared helpers. Everything here targets the private ltest network only (fake secrets, fake data).
import crypto from 'k6/crypto';
import encoding from 'k6/encoding';
import http from 'k6/http';

export const TENANTS = parseInt(__ENV.LT_TENANTS || '50');
export const STREAM = __ENV.STREAM_URL || 'http://stream:8004';
export const AIHOST = __ENV.AIHOST_URL || 'http://aihost:8003';
export const USAGE = __ENV.USAGE_URL || 'http://usage:8008';
const SECRET = 'loadtest-fake-jwt-secret-not-real-0123456789';
const CREDIT_SECRET = 'loadtest-fake-credit-secret-0123456789ab';

// Deterministic ids must match seed.sql (md5('<kind>-<i>')::uuid).
export function uuidOf(s) {
  const h = crypto.md5(s, 'hex');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20, 32)}`;
}
const b64 = (o) => encoding.b64encode(JSON.stringify(o), 'rawurl');
export function jwt(i) {
  const t = uuidOf(`t-${i}`);
  const head = b64({ alg: 'HS256', typ: 'JWT' });
  const body = b64({
    iss: 'livento-auth', aud: 'livento-api', token_type: 'access', email_verified: true, legal_version: '2026-10-21', user_id: uuidOf(`u-${i}`),
    tenant_ids: [t], tenant_roles: { [t]: 'owner' }, exp: Math.floor(Date.now() / 1000) + 7200,
  });
  const sig = encoding.b64encode(crypto.hmac('sha256', SECRET, `${head}.${body}`, 'binary'), 'rawurl');
  return `${head}.${body}.${sig}`;
}
export function tokens() { const a = []; for (let i = 1; i <= TENANTS; i++) a.push(jwt(i)); return a; }
export function grantAll() {
  for (let i = 1; i <= TENANTS; i++) {
    http.post(`${USAGE}/internal/v1/live-credits/grants`, JSON.stringify({
      tenant_id: uuidOf(`t-${i}`), amount_ms: 36000000, actor_id: 'lt', reason: 'load test fake grant', grant_key: `g-${i}`,
    }), { headers: { 'Content-Type': 'application/json', 'X-Livento-Internal-Secret': CREDIT_SECRET } });
  }
}
export function auth(tok, ep) {
  return { headers: { Authorization: `Bearer ${tok}`, 'Content-Type': 'application/json' }, tags: { ep } };
}
export const pick = (n) => 1 + Math.floor(Math.random() * n);
// Forces per-endpoint sub-metrics into the summary export.
export function epThresholds(eps) {
  const t = {};
  for (const e of eps) { t[`http_req_duration{ep:${e}}`] = ['max>=0']; t[`http_req_failed{ep:${e}}`] = ['rate>=0']; }
  return t;
}
