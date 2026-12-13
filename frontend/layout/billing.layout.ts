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
  const states = ['confirmed', 'unknown', 'duplicate', 'legacy', 'conflict', 'proof', 'confirmed', 'confirmed'];
  const attempts = states.map((settlement_state, i) => ({
    id: String(i), request_id: String(i), payment_required: i !== 1,
    created_at: clock, method: 'GET', path: '/quote/' + 'long-route-'.repeat(8) + i,
    final_status_code: i === 7 ? undefined : i === 0 ? 503 : 200, upstream_status_code: i === 6 ? undefined : i === 0 ? 503 : 200,
    error_type: i === 7 ? 'delivery_interrupted' : undefined,
    payment_completed: settlement_state === 'confirmed' || i === 3, settlement_state, status: 'completed',
    amount_usd: settlement_state === 'confirmed' ? '0.000001' : i === 3 ? '999' : null,
    settlement: settlement_state === 'confirmed' ? { protocol: 'mpp', network: 'eip155:1', amount: '1', reference: '0x' + 'a'.repeat(64) } : null
  }));
  const period = {
    range: { from: clock, to: clock }, total_routes: 2, total_requests: attempts.length,
    total_earnings_usd: 0.000003, success_rate: 100 * 3/7
  };
  const fixture: Record<string, unknown> = {
    '/auth/me': { id: 'a', username: 'Reviewer', role: 'user' },
    '/api/v1/projects': [],
    '/api/v1/projects/test/full': { id:'test', owner_user_id:'a', name:'Demo', slug:'demo' },
    '/api/v1/payment-methods': [{id:'method', name:'Tempo', protocol:'mpp'}],
    '/api/v1/payment-method-assets': [{id:'asset', payment_method_id:'method', symbol:'TEST'}],
    '/api/v1/facilitators': [], '/api/v1/system/proxy-url': {proxy_url:local},
    '/api/v1/project-payment-methods': [{ id:'binding', payment_method_id:'method', asset_id:'asset',
      scheme:'charge',enabled:true,config:{rpc_url:'https://rpc.example.invalid',network:'eip155:42431'}}], '/api/v1/request-logs': attempts,
    '/api/v1/stats/dashboard': { period, previous_period: { ...period, total_earnings_usd: 0 } },
    '/api/v1/stats/recent-requests': [{ ...attempts[0], status_code: 503, payment_channel: 'mpp' },
      {...attempts[7],status_code:null,payment_channel:'mpp'}],
    '/api/v1/stats/top-routes': [{ path_pattern: '/quote', price_usd: '0.000001', total_requests: 5, revenue_usd: 0.000001 }],
    '/api/v1/stats/daily': {
      granularity: 'hour',
      points: [0, 2].map((h) => ({ time: new Date(Date.UTC(2026, 9, 20, h)).toISOString(), total_requests: 1, earnings_usd: 0.000001 }))
    },
    '/healthz': { status: 'ok' }
  };
  await page.addInitScript(() => {
    if(location.pathname==='/projects/edit')history.replaceState({usr:{id:'test'},idx:0},'');
    const session = btoa(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 180 }));
    localStorage.setItem('serviceToken', 'local.' + session + '.fixture');
  });
  let savedNetwork = '';
  await page.route('**/*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname === '/config.js') {
      return route.fulfill({ contentType: 'application/javascript', body:
        'window.__CONFIG__ = { API_URL: location.origin, PROXY_URL: location.origin };' });
    }
    if (url.pathname==='/api/v1/project-payment-methods/binding' && route.request().method()==='PUT') {
      savedNetwork=route.request().postDataJSON().config.network;
      return route.fulfill({json:{}});
    }
    if (url.pathname in fixture) return route.fulfill({ json: fixture[url.pathname] });
    if (url.origin !== local) return route.abort();
    if (['/requests', '/dashboard', '/projects/edit'].includes(url.pathname)) {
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
        for (const [i,label] of [[1,'Unverified'],[5,'Proof'],[6,'Delivery unknown'],[7,'Delivery failed']] as const) {
          const row=Array.from(main.querySelectorAll('tbody tr')).find(r=>r.textContent?.includes('long-route-'+i));
          if(!row?.textContent?.includes(label))problems.push('request '+i+' missing '+label);
        }
        if (content.includes('$999')) problems.push('unverified amount shown');
        if (!content.includes('503') || !content.includes('Delivery failed')) problems.push('hidden delivery failure');
      } else if(!content.includes("Unknown")) {
        problems.push('missing HTTP evidence presented as a status');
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
  await runtime.goto('projects/edit');
  await page.getByRole('tab',{name:'Payment Methods'}).click();
  await page.locator('main tbody tr').first().getByRole('button').first().click();
  const field=page.locator('input[name="network"]');
  if(await field.inputValue({timeout:5000})!=='eip155:42431')throw Error('project network lost on edit');
  if(await page.locator('[role="dialog"]').filter({has:field}).evaluate(e=>e.scrollWidth>e.clientWidth+1))throw Error('payment configuration overflow');
  await runtime.snapshot('tempo', spec);
  await field.fill('eip155:4217');
  await page.getByRole('button',{name:'Save Changes'}).click();
  await field.waitFor({state:'detached',timeout:5000});
  if(savedNetwork!=='eip155:4217')throw Error('network not saved');
});
