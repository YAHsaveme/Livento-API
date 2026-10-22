// Scenario (a): read APIs under N closed-loop virtual users (no think time = worst case / saturation search).
// LT_VUS, LT_DUR set per run by run.sh.
import http from 'k6/http';
import { check } from 'k6';
import { TENANTS, STREAM, AIHOST, USAGE, uuidOf, tokens, grantAll, auth, pick, epThresholds } from './lib.js';

const EPS = ['sessions_list', 'sessions_history', 'session_get', 'readiness', 'products', 'credit_summary'];
export const options = {
  vus: parseInt(__ENV.LT_VUS || '1'), duration: __ENV.LT_DUR || '30s',
  thresholds: epThresholds(EPS), summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
};
export function setup() { grantAll(); return { toks: tokens() }; }
export default function (d) {
  const i = pick(TENANTS), t = uuidOf(`t-${i}`), tok = d.toks[i - 1];
  const sid = uuidOf(`s-${i}-${pick(100)}`);
  const base = `/api/v1/workspaces/${t}`;
  const from = new Date(Date.now() - 30 * 864e5).toISOString(), to = new Date(Date.now() + 36e5).toISOString();
  const r = [
    http.get(`${STREAM}${base}/streams?limit=50`, auth(tok, 'sessions_list')),
    http.get(`${STREAM}${base}/streams/history?limit=25&from=${from}&to=${to}`, auth(tok, 'sessions_history')),
    http.get(`${STREAM}${base}/streams/${sid}`, auth(tok, 'session_get')),
    http.get(`${STREAM}${base}/streams/${sid}/readiness`, auth(tok, 'readiness')),
    http.get(`${AIHOST}${base}/products?limit=50`, auth(tok, 'products')),
    http.get(`${USAGE}${base}/live-credits/summary`, auth(tok, 'credit_summary')),
  ];
  check(r, { '2xx': (rs) => rs.every((x) => x.status >= 200 && x.status < 300) });
}
