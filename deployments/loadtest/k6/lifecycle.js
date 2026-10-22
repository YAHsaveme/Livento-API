// Scenario (b): many tenants concurrently create + prepare sessions (API side only; Runtime/LLM/TTS/avatar/LiveKit/Facebook are NOT in the loop).
// One iteration = two "virtual sessions" per tenant VU:
//   facebook (production path): create -> get -> readiness -> events -> cancel   (start is blocked without a platform-connector Live binding)
//   tiktok   (legacy path)    : create -> start (scheduled->preparing, event emitted) -> cancel
import http from 'k6/http';
import { Counter, Trend } from 'k6/metrics';
import { TENANTS, STREAM, uuidOf, tokens, auth, epThresholds } from './lib.js';

const EPS = ['create', 'get', 'readiness', 'events', 'start', 'cancel'];
const flowOk = new Counter('flow_ok');
const flowFail = new Counter('flow_fail');
const flowMs = new Trend('flow_ms', true);
export const options = {
  vus: parseInt(__ENV.LT_VUS || '1'), duration: __ENV.LT_DUR || '30s',
  thresholds: epThresholds(EPS), summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
};
export function setup() { return { toks: tokens() }; }
export default function (d) {
  const i = ((__VU - 1) % TENANTS) + 1, t = uuidOf(`t-${i}`), tok = d.toks[i - 1];
  const base = `${STREAM}/api/v1/workspaces/${t}/streams`;
  const t0 = Date.now();
  const mk = (platform, extra) => JSON.stringify(Object.assign({
    ai_host_id: uuidOf(`h-${i}`), ai_host_config_id: uuidOf(`c-${i}`), title: `lt ${__VU}-${__ITER}`, platform,
    platform_account_id: `fake-page-${i}`,
    scheduled_start_at: new Date(Date.now() + 3600e3).toISOString(), scheduled_end_at: new Date(Date.now() + 7200e3).toISOString(),
  }, extra));
  const create = (platform, extra) => {
    const p = auth(tok, 'create');
    p.headers['Idempotency-Key'] = `lt-${platform}-${__VU}-${__ITER}-${Date.now()}`;
    const c = http.post(base, mk(platform, extra), p);
    if (c.status !== 201 && __ITER === 0 && __VU === 1) console.log(`create ${platform} failed ${c.status} ${String(c.body).slice(0, 300)}`);
    return c;
  };
  let ok = true;
  const f = create('facebook', { platform_connection_id: uuidOf(`p-${i}`) });
  if (f.status === 201) {
    const sid = f.json('data.id');
    const g = http.get(`${base}/${sid}`, auth(tok, 'get'));
    const rd = http.get(`${base}/${sid}/readiness`, auth(tok, 'readiness'));
    const ev = http.get(`${base}/${sid}/events`, auth(tok, 'events'));
    const cn = http.post(`${base}/${sid}/cancel`, '{}', auth(tok, 'cancel'));
    ok = ok && [g, rd, ev, cn].every((r) => r.status === 200);
  } else ok = false;
  const tk = create("tiktok", {});
  if (tk.status === 201) {
    const sid = tk.json("data.id");
    const st = http.post(`${base}/${sid}/start`, '{}', auth(tok, 'start'));
    const cn = http.post(`${base}/${sid}/cancel`, '{}', auth(tok, 'cancel'));
    if (st.status >= 300 && __ITER === 0 && __VU === 1) console.log(`start ${st.status} ${String(st.body).slice(0, 200)}`);
    ok = ok && st.status < 300 && cn.status === 200;
  } else ok = false;
  flowMs.add(Date.now() - t0);
  (ok ? flowOk : flowFail).add(1);
}
