import http from 'k6/http';
export const options = { scenarios: { fixed: { executor: 'constant-arrival-rate', rate: Number(__ENV.RPS || 100), timeUnit: '1s', duration: __ENV.DURATION || '5m', preAllocatedVUs: 50, maxVUs: 500 } }, summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)'] };
export default function () { http.get((__ENV.URL || 'http://localhost:8080') + '/api/orders?delay=10ms'); }
