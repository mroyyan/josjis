#!/usr/bin/env node
// Retakes the README screenshots (docs/img/*.png) from a running panel that has
// sample data: 1440x900, dark theme, no animations. Signs in through the API
// (password, then the authenticator code), so it works with the passkey sign-in page.
//
//   PANEL_URL=http://127.0.0.1:18890 JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=... \
//     node tools/e2e/readme-shots.mjs [name ...]
//
// With names (dashboard, sites, add-site, deployments, wordpress, monitoring,
// backups, hardening, settings) only those are taken. JJ_SHOTS_OUT changes the
// output folder, JJ_SHOTS_SITE / JJ_SHOTS_WP the sample site names (defaults
// laravel.test and wp.test). If `pngquant` or `optipng` is installed the images
// are shrunk. Nothing secret is on these pages and nothing is printed.

import { execFileSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { Api, Chrome, UA, config, main, sleep } from './lib.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const out = process.env.JJ_SHOTS_OUT || path.join(root, 'docs', 'img');
const site = process.env.JJ_SHOTS_SITE || 'laravel.test';
const wp = process.env.JJ_SHOTS_WP || 'wp.test';

const click = (text, sel) => `(() => { const e = [...document.querySelectorAll(${JSON.stringify(sel)})].find((x) => x.textContent.includes(${JSON.stringify(text)})); if (!e) return false; e.click(); return true; })()`;

const SHOTS = {
  dashboard: { url: '/' },
  sites: { url: '/sites' },
  'add-site': { url: '/sites', files: ['add-site.png', 'add-site-type.png'], async run(p) {
    if (!await p.eval(click('Add website', 'a,button'))) throw new Error('no Add website button');
    await p.waitFor(`!!document.querySelector('dialog[open] .jj-cat')`);
    await sleep(600);
    await p.screenshot(path.join(out, 'add-site.png'));
    if (!await p.eval(click('Websites', 'dialog[open] .jj-cat'))) throw new Error('no Websites category');
    await sleep(800);
    await p.screenshot(path.join(out, 'add-site-type.png'));
  } },
  deployments: { url: `/sites/${site}/deployments` },
  wordpress: { url: `/sites/${wp}/wordpress` },
  monitoring: { url: '/monitoring' },
  backups: { url: '/backups' },
  hardening: { url: '/security/hardening' },
  settings: { url: '/settings', async run(p) {
    // The Recent activity card lists this script's own sign-ins (and any failed ones), so it is hidden.
    await p.eval(`(() => { for (const h of document.querySelectorAll('section.jj-card h2')) { if (h.textContent.trim() === 'Recent activity') h.closest('section').style.visibility = 'hidden'; }
      const e = [...document.querySelectorAll('section.jj-card h2')].find((x) => x.textContent.trim() === 'Panel address'); if (e) e.closest('section').scrollIntoView({ block: 'start' }); window.scrollBy(0, -210); })()`);
    await sleep(500);
    await p.screenshot(path.join(out, 'settings.png'));
  } },
};

main(async () => {
  const cfg = config();
  const want = process.argv.slice(2);
  for (const w of want) if (!SHOTS[w]) { console.error(`unknown shot ${w}; known: ${Object.keys(SHOTS).join(', ')}`); return 2; }
  const names = want.length ? want : Object.keys(SHOTS);
  const api = new Api(cfg);
  const chrome = await Chrome.launch({ width: 1440, height: 900 });
  const written = [];
  try {
    const cookies = await api.signIn();
    const page = await chrome.page();
    await page.useSession(cfg.origin, cookies, UA);
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
    await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: 'dark' }, { name: 'prefers-reduced-motion', value: 'reduce' }] });
    await page.send('Page.addScriptToEvaluateOnNewDocument', { source: `
      document.addEventListener('DOMContentLoaded', () => { const s = document.createElement('style');
        s.textContent = '*,*::before,*::after{animation:none!important;transition:none!important;caret-color:transparent!important}'; document.head.appendChild(s); });` });
    for (const n of names) {
      const s = SHOTS[n];
      const status = await page.goto(cfg.origin + s.url);
      const here = await page.eval('location.pathname');
      if (status !== 200 || /\/login/.test(here)) throw new Error(`${n}: got HTTP ${status} at ${here} (signed out or missing page)`);
      // idle: no loading text left and nothing changing for a moment
      await page.waitFor(`!/Loading/i.test(document.body.innerText)`, 8000);
      await sleep(1800);
      if (s.run) await s.run(page); else await page.screenshot(path.join(out, n + '.png'));
      written.push(...(s.files || [n + '.png']).map((f) => path.join(out, f)));
      console.log(`took ${n}`);
    }
  } finally {
    await api.signOut().catch(() => {});
    await chrome.close();
  }
  shrink(written);
  return 0;
});

function shrink(files) {
  for (const [bin, args] of [['pngquant', ['--force', '--skip-if-larger', '--quality=70-95', '--ext', '.png']], ['optipng', ['-quiet', '-o2']]]) {
    try { execFileSync(bin, ['--version'], { stdio: 'ignore' }); } catch { continue; }
    for (const f of files) { try { execFileSync(bin, [...args, f], { stdio: 'ignore' }); } catch { /* keep the original */ } }
    return;
  }
}
