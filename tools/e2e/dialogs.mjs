#!/usr/bin/env node
// Opens every confirmation dialog it can find and checks it, then cancels. It
// never confirms anything, so nothing is changed on the server.
//
//   JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=... node tools/e2e/dialogs.mjs
//
// Dialogs that need data (a monitor, a site, a staging copy, another session)
// are skipped with a note when the panel has none. For each dialog it checks the
// title, that a typed confirmation (when one is asked) keeps the danger button
// disabled until the text matches, that the button is styled as dangerous, and that
// Cancel closes it.

import { Api, Chrome, UA, config, main, sleep, suite } from './lib.mjs';

const buttons = (re, within) => `[...document.querySelectorAll(${JSON.stringify(within || 'button')})].filter((b) => ${re}.test(b.textContent.trim()) && (${JSON.stringify(!!within)} || !b.closest('dialog')))`;

async function check(t, page, label, { clickIndex, title, danger = true, typed, optionalTyped }) {
  await page.eval(clickIndex);
  const open = await page.waitFor(`!!document.querySelector('dialog[open].jj-confirm')`, 4000);
  if (!t.ok(open, `${label}: the confirmation opens`)) return;
  const d = await page.eval(`(() => { const d = document.querySelector('dialog[open].jj-confirm');
    const input = d.querySelector('input[type=text]'), buttons = [...d.querySelectorAll('.jj-ask-row button')];
    return { title: d.querySelector('h2')?.textContent || '', danger: d.classList.contains('jj-confirm-danger'),
      goDanger: !!d.querySelector('button.jj-confirm-go'), typedText: d.querySelector('.jj-confirm-type strong')?.textContent || '',
      hasInput: !!input, goDisabled: buttons[1]?.disabled, cancel: buttons[0]?.textContent.trim(), go: buttons[1]?.textContent.trim() }; })()`);
  t.ok(title.test(d.title), `${label}: title "${d.title}"`, `expected ${title}`);
  t.ok(!!d.go && d.cancel === 'Cancel', `${label}: has Cancel and a confirm button ("${d.go}")`);
  if (danger) t.ok(d.danger && d.goDanger, `${label}: the confirm button is a danger button`);
  if (typed !== undefined || (optionalTyped && d.hasInput)) {
    t.ok(d.hasInput && d.goDisabled, `${label}: asks for typed text and the confirm button starts disabled`);
    const want = d.typedText;
    t.ok(typed === undefined || typed === true || want === typed, `${label}: asks to type "${want}"`, `expected ${typed}`);
    await page.eval(`document.querySelector('dialog[open].jj-confirm input[type=text]').focus()`);
    await page.send('Input.insertText', { text: 'wrong' });
    t.ok(await page.eval(`document.querySelectorAll('dialog[open].jj-confirm .jj-ask-row button')[1].disabled`), `${label}: still disabled with the wrong text`);
    await page.eval(`(() => { const i = document.querySelector('dialog[open].jj-confirm input[type=text]'); i.value = ''; i.dispatchEvent(new Event('input')); })()`);
    await page.send('Input.insertText', { text: want });
    t.ok(!(await page.eval(`document.querySelectorAll('dialog[open].jj-confirm .jj-ask-row button')[1].disabled`)), `${label}: enabled once the text matches`);
  } else {
    if (!optionalTyped) t.ok(!d.hasInput, `${label}: no typed text asked`);
  }
  await page.eval(`document.querySelectorAll('dialog[open].jj-confirm .jj-ask-row button')[0].click()`);
  t.ok(await page.waitFor(`!document.querySelector('dialog[open].jj-confirm')`, 3000), `${label}: Cancel closes it`);
  await sleep(150);
}

// Every matching button on the current page, one after the other.
async function eachButton(t, page, label, re, opts) {
  const n = await page.eval(`${buttons(re)}.length`);
  if (!n) return t.skip(label, 'no such button on this panel');
  for (let i = 0; i < n; i++) {
    const name = await page.eval(`${buttons(re)}[${i}]?.closest('li, tr, .jj-row, article, div')?.textContent.trim().replace(/\\s+/g, ' ').slice(0, 30) || ''`);
    const o = typeof opts === 'function' ? await opts(i, name) : opts;
    await check(t, page, `${label} #${i + 1}`, { ...o, clickIndex: `${buttons(re)}[${i}].click()` });
  }
}

main(async () => {
  const cfg = config();
  const t = suite('dialogs');
  const api = new Api(cfg);
  const other = new Api(cfg);
  const chrome = await Chrome.launch();
  try {
    const cookies = await api.signIn();
    const page = await chrome.page();
    await page.useSession(cfg.origin, cookies, UA);
    const sites = await api.raw('GET', '/api/v1/sites');
    const list = Array.isArray(sites.data) ? sites.data : sites.data?.sites || [];
    const domains = list.map((s) => s.domain || s.name).filter(Boolean);

    await page.goto(cfg.origin + '/uptime');
    await page.waitFor(`document.querySelectorAll('button').length > 3`);
    await sleep(800);
    await eachButton(t, page, 'uptime: delete monitor', /^Delete$/, { title: /^Delete the monitor/ });

    await page.goto(cfg.origin + '/components');
    await sleep(1500);
    await eachButton(t, page, 'components: remove', /^Remove$/, { title: /^Remove /, typed: undefined, optionalTyped: true });

    // The PHP extensions list lives in a dialog of its own.
    const ext = await page.eval(`(() => { const b = [...document.querySelectorAll('button')].find((x) => /extensions/i.test(x.textContent) && !x.closest('dialog')); if (b) { b.click(); return true; } return false; })()`);
    if (ext && await page.waitFor(`!!document.querySelector('dialog[open]')`, 3000)) {
      await sleep(800);
      const n = await page.eval(`[...document.querySelectorAll('dialog[open] button')].filter((b) => b.textContent.trim() === 'Remove').length`);
      if (n) await check(t, page, 'extension remove', { clickIndex: `[...document.querySelectorAll('dialog[open] button')].filter((b) => b.textContent.trim() === 'Remove')[0].click()`, title: /^Remove the .* extension/ });
      else t.skip('extension remove', 'no installed extension');
    } else t.skip('extension remove', 'no extensions dialog on this panel');

    // Sign out all others needs a second session.
    await other.signIn();
    await page.goto(cfg.origin + '/account');
    await page.waitFor(`${buttons('/^Sign out all others$/')}.some((b) => !b.hidden)`, 8000);
    await eachButton(t, page, 'account: sign out others', /^Sign out all others$/, { title: /^Sign out all other sessions/ });

    if (!domains.length) { t.skip('site remove, staging push', 'the panel has no site'); }
    else {
      await page.goto(`${cfg.origin}/sites/${domains[0]}`);
      await sleep(1500);
      await eachButton(t, page, 'site: remove', /^Remove site$/, { title: /^Remove /, typed: domains[0] });
      let pushed = false;
      for (const d of domains) {
        await page.goto(`${cfg.origin}/sites/${d}/wordpress`);
        await sleep(1500);
        const has = await page.eval(`${buttons('/^Push to /')}.length`);
        if (!has) continue;
        pushed = true;
        await page.eval(`${buttons('/^Push to /')}[0].click()`);
        if (await page.waitFor(`!!document.querySelector('dialog[open] .jj-addgo')`, 4000)) {
          await check(t, page, `staging push (${d})`, { clickIndex: `[...document.querySelectorAll('dialog[open] button')].find((b) => /^Back up and push$/.test(b.textContent.trim())).click()`, title: /^Replace /, typed: true });
        }
        break;
      }
      if (!pushed) t.skip('staging push', 'no staging copy of a WordPress site');
    }
  } finally {
    await other.signOut().catch(() => {});
    await api.signOut().catch(() => {});
    await chrome.close();
  }
  return t.finish();
});
