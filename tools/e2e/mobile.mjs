#!/usr/bin/env node
// Phone-sized check: at 375x800 no main page may scroll sideways
// (scrollWidth == clientWidth). Screenshots go to JJ_E2E_OUT (default tools/e2e/out).
//
//   JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=... node tools/e2e/mobile.mjs

import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { Api, Chrome, UA, config, main, sleep, suite } from './lib.mjs';

const PAGES = ['/', '/sites', '/components', '/databases', '/backups', '/logs', '/tokens', '/notifications', '/docker', '/servers', '/server',
  '/account', '/settings', '/security', '/security/hardening', '/security/permissions', '/certificates', '/updates', '/uptime', '/monitoring'];
const SITE_PAGES = ['', '/env', '/deployments', '/files', '/processes', '/protect', '/sftp', '/tasks', '/wordpress'];

main(async () => {
  const cfg = config();
  const t = suite('mobile');
  const out = process.env.JJ_E2E_OUT || path.join(path.dirname(fileURLToPath(import.meta.url)), 'out');
  const api = new Api(cfg);
  const chrome = await Chrome.launch({ width: 375, height: 800 });
  try {
    const cookies = await api.signIn();
    const sites = await api.raw('GET', '/api/v1/sites');
    const list = Array.isArray(sites.data) ? sites.data : sites.data?.sites || [];
    const first = list.map((s) => s.domain || s.name).filter(Boolean)[0];
    const pages = [...PAGES, ...(first ? SITE_PAGES.map((p) => `/sites/${first}${p}`) : [])];

    const page = await chrome.page();
    await page.useSession(cfg.origin, cookies, UA);
    await page.mobile(375, 800);
    for (const p of pages) {
      const status = await page.goto(cfg.origin + p);
      if (status === 404) { t.skip(p, 'not found on this version'); continue; }
      await sleep(1200);
      const m = await page.eval(`({ sw: document.documentElement.scrollWidth, cw: document.documentElement.clientWidth, bw: document.body.scrollWidth,
        wide: [...document.querySelectorAll('body *')].filter((e) => e.getBoundingClientRect().right > document.documentElement.clientWidth + 1 && !e.closest('[hidden]')).slice(0, 3).map((e) => e.tagName.toLowerCase() + (e.className ? '.' + String(e.className).split(' ')[0] : '')) })`);
      if (/\/login$/.test(new URL(await page.eval('location.href')).pathname)) { t.ok(false, `${p}: the session was not accepted (sent to the sign-in page)`); continue; }
      t.ok(status === 200 && m.sw === m.cw, `${p || '/'}: no sideways scroll at 375px (scrollWidth ${m.sw}, clientWidth ${m.cw})`,
        status !== 200 ? `HTTP ${status}` : `wider than the screen: ${m.wide.join(', ')}`);
      await page.screenshot(path.join(out, 'mobile' + (p === '/' ? '-home' : p.replace(/[^\w]+/g, '-')) + '.png'));
    }
    console.log(`screenshots: ${out}`);
  } finally {
    await api.signOut().catch(() => {});
    await chrome.close();
  }
  return t.finish();
});
