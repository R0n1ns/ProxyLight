import http from 'k6/http';
import exec from 'k6/execution';
import { Rate } from 'k6/metrics';

const failures = new Rate('bench_errors');
const rate = Number(__ENV.RPS || 100);
// Allocate the safety margin before arrivals begin; never grow the pool under load.
const vus = Math.min(2000, Math.max(256, Math.ceil(rate * 0.5)));
export const options = {
  scenarios: { fixed: { executor: 'constant-arrival-rate', rate, timeUnit: '1s',
    duration: __ENV.DURATION || '5m', preAllocatedVUs: vus, maxVUs: vus,
    gracefulStop: '10s' } },
  discardResponseBodies: true,
  summaryTrendStats: ['min', 'avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
  systemTags: ['status', 'method', 'name', 'proto', 'scenario', 'expected_response'],
};
const bodies = {};
for (const n of [0, 1024, 16384, 65536, 131072]) bodies[n] = 'a'.repeat(n);
export default function () {
  const seq = exec.scenario.iterationInTest;
  const hash = Math.imul((seq + 42) | 0, 2654435761) >>> 0;
  const i = hash % Number(__ENV.ROUTES || 100);
  const type = i % 10 < 6 ? 'exact' : i % 10 < 9 ? 'prefix' : 'regex';
  const path = `/bench/${type}/${i}` + (type === 'prefix' ? '/item' : type === 'regex' ? '/123' : '');
  const b = (hash >>> 8) % 100;
  const fixed = Number(__ENV.BODY_BYTES || -1);
  const size = fixed >= 0 ? fixed : b < 50 ? 0 : b < 75 ? 1024 : b < 90 ? 16384 : 65536;
  const method = fixed >= 0 || size > 0 ? 'POST' : 'GET';
  const res = http.request(method, __ENV.URL + path + '?v=1', size ? bodies[size] : null, {
    headers: { Host: 'bench.test', 'X-Bench': 'yes', Cookie: 'bench=canary', 'Content-Type': 'application/octet-stream' },
    tags: { name: 'synthetic-request' }, timeout: '5s', redirects: 0,
  });
  failures.add(res.status !== 200 || (__ENV.PROTOCOL === 'h2' && res.proto !== 'HTTP/2.0'));
}
export function handleSummary(data) {
  return { [__ENV.OUT + '/summary.json']: JSON.stringify(data, null, 2) };
}
