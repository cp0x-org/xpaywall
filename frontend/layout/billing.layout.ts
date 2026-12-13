import { defineScenario } from '@uilint/cli';
import { defineLayoutSpec, gte, inside } from '@uilint/core';
import { readFileSync } from 'node:fs';

const spec = defineLayoutSpec(ctx => {
  ctx.must(inside(ctx.el('main', 'Admin'), ctx.view, { left: gte(0), right: gte(0) }, 'Content fits the screen'));
});

export default defineScenario('billing', async runtime => {
  const { page } = runtime;
  const local = 'http://127.0.0.1:4377';
  const clock = new Date().toISOString();
  const states = ['confirmed', 'unknown', 'duplicate', 'legacy', 'conflict'];
  const attempts = states.map((settlement_state, i) => ({
    id: String(i), request_id: String(i), payment_required: true,
    created_at: clock, method: 'GET', path: '/quote/' + 'long-route-'.repeat(8) + i,
    final_status_code: i === 0 ? 503 : 200, upstream_status_code: i === 0 ? 503 : 200,
    payment_completed: i === 0 || i === 3, settlement_state, status: 'completed',
    amount_usd: i === 0 ? '0.000001' : i === 3 ? '999' : null,
    settlement: i === 0 ? { protocol: 'mpp', network: 'eip155:1', amount: '1', reference: '0x' + 'a'.repeat(64) } : null
  }));
  const period = {
    range: { from: clock, to: clock }, total_routes: 2, total_requests: 5,
    total_earnings_usd: 0.000001, success_rate: 20
  };
  const fixture: Record<string, unknown> = {
    '/auth/me': { id: 'a', username: 'Reviewer', role: 'user' },
    '/api/v1/projects': [], '/api/v1/request-logs': attempts,
    '/api/v1/stats/dashboard': { period, previous_period: { ...period, total_earnings_usd: 0 } },
    '/api/v1/stats/recent-requests': [{ ...attempts[0], status_code: 503, payment_channel: 'mpp' }],
    '/api/v1/stats/top-routes': [{ path_pattern: '/quote', price_usd: '0.000001', total_requests: 5, revenue_usd: 0.000001 }],
    '/api/v1/stats/daily': {
      granularity: 'hour',
      points: [0, 2].map((h) => ({ time: new Date(Date.UTC(2026, 9, 20, h)).toISOString(), total_requests: 1, earnings_usd: 0.000001 }))
    },
    '/healthz': { status: 'ok' }
  };
  await page.addInitScript(() => {
    const session = btoa(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 180 }));
    localStorage.setItem('serviceToken', 'local.' + session + '.fixture');
  });
  await page.route('**/*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname === '/config.js') {
      return route.fulfill({ contentType: 'application/javascript', body:
        'window.__CONFIG__ = { API_URL: location.origin, PROXY_URL: location.origin };' });
    }
    if (url.pathname in fixture) return route.fulfill({ json: fixture[url.pathname] });
    if (url.origin !== local) return route.abort();
    if (['/requests', '/dashboard'].includes(url.pathname)) {
      return route.fulfill({contentType:'text/html',body:readFileSync('../adminpanel/dist/index.html','utf-8')});
    }
    return route.continue();
  });
  for (const view of ['requests', 'dashboard']) {
    await runtime.goto(view);
    await page.waitForSelector('main tbody tr', { timeout: 10000 });
    if (view === 'dashboard') {
      await page.waitForSelector('[aria-label="Confirmed revenue, 2 two-hour UTC intervals"]');
    }
    const issues = await page.evaluate((screen) => {
      const problems: string[] = [];
      const main = document.querySelector('main')!;
      if (document.documentElement.scrollWidth > innerWidth + 1) problems.push('page overflow');
      const content = main.textContent ?? '';
      if (!content.includes('$0.000001')) problems.push('lost payment precision');
      if (screen === 'requests') {
        for (const label of ['Confirmed', 'Unverified', 'Duplicate', 'Conflict']) {
          if (!content.includes(label)) problems.push(label);
        }
        if (content.includes('$999')) problems.push('unverified amount shown');
        if (!content.includes('503') || !content.includes('Delivery failed')) problems.push('hidden delivery failure');
      } else if (!content.toLowerCase().includes('confirmed')) {
        problems.push('ambiguous billing');
      }
      for (const el of main.querySelectorAll<HTMLElement>('.MuiChip-root, [data-billing]')) {
        if (el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1) problems.push('clipped status or amount');
      }
      return problems;
    }, view);
    if (issues.length) throw Error(view + ' ' + issues.join(', '));
    await runtime.snapshot(view, spec);
  }
});
