#!/usr/bin/env node
// Passkeys end to end in headless Chrome with a virtual authenticator:
// register a passkey, sign in with password + passkey, sign in with the passkey
// alone, then remove everything it created.
//
//   JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=... node tools/e2e/passkey.mjs
//
// Passkeys need the name localhost (not an IP address), so a 127.0.0.1 PANEL_URL
// is rewritten to localhost. The panel must be reachable there.

import { Api, Chrome, config, main, nextCode, sleep, suite } from './lib.mjs';

const B64 = `
const b64u = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\\+/g, '-').replace(/\\//g, '_').replace(/=+$/, '');
const unb64 = (v) => { v = v.replace(/-/g, '+').replace(/_/g, '/'); while (v.length % 4) v += '='; return Uint8Array.from(atob(v), (c) => c.charCodeAt(0)).buffer; };
// The panel limits sign-in related calls to about six a minute per user: wait and retry on 429.
const post = async (p, b) => {
  const csrf = (await (await fetch('/api/v1/me')).json()).csrf;
  for (let i = 0; ; i++) {
    const r = await fetch(p, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }, body: JSON.stringify(b) });
    if ((r.status === 429 || r.headers.get('retry-after')) && i < 4) { await new Promise((ok) => setTimeout(ok, (Number(r.headers.get('retry-after')) || 30) * 1000 + 500)); continue; }
    return { status: r.status, data: await r.json().catch(() => ({})) };
  }
};
`;

main(async () => {
  const cfg = config({ host: 'localhost' });
  const t = suite('passkey');
  const name = `e2e-${Date.now().toString(36)}`;
  const api = new Api(cfg);
  const chrome = await Chrome.launch();
  let wasPasswordless = false;
  try {
    const cookies = await api.signIn();
    const page = await chrome.page();
    await page.useSession(cfg.origin, cookies);
    await page.goto(cfg.origin + '/account');
    t.ok(page.status === 200, 'account page loads with the injected session', `HTTP ${page.status}`);

    await page.send('WebAuthn.enable');
    const { authenticatorId } = await page.send('WebAuthn.addVirtualAuthenticator', { options: {
      protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true } });

    const before = (await api.raw('GET', '/api/v1/account/passkeys')).data;
    wasPasswordless = !!before?.login;
    if (!before?.available) { t.ok(false, 'passkeys are available at this address', before?.reason); return t.finish(); }

    // ---- register (in the page, so the browser's own WebAuthn does the work)
    const code = await nextCode(cfg);
    const reg = await page.eval(`(async () => { ${B64}
      const re = await post('/api/v1/auth/reauth', { code: ${JSON.stringify(code)} });
      if (re.status >= 300) return 'reauth ' + re.status;
      const o = await post('/api/v1/account/passkeys/register/options', { password: ${JSON.stringify(cfg.password)}, name: ${JSON.stringify(name)} });
      if (o.status !== 200) return 'options ' + o.status + ' ' + (o.data.error || '');
      const d = o.data;
      const cred = await navigator.credentials.create({ publicKey: { rp: d.rp, user: { id: unb64(d.user.id), name: d.user.name, displayName: d.user.displayName }, challenge: unb64(d.challenge), pubKeyCredParams: d.pubKeyCredParams, timeout: d.timeout, excludeCredentials: (d.excludeCredentials || []).map((c) => ({ type: c.type, id: unb64(c.id) })), authenticatorSelection: d.authenticatorSelection, attestation: d.attestation } });
      const f = await post('/api/v1/account/passkeys/register', { client_data: b64u(cred.response.clientDataJSON), attestation: b64u(cred.response.attestationObject), transports: cred.response.getTransports ? cred.response.getTransports() : [] });
      return f.status === 201 ? 'ok' : 'register ' + f.status + ' ' + (f.data.error || '');
    })()`);
    t.ok(reg === 'ok', 'a passkey registers with the virtual authenticator', reg);
    const creds = await page.send('WebAuthn.getCredentials', { authenticatorId });
    t.ok(creds.credentials.length === 1 && creds.credentials[0].isResidentCredential, 'the authenticator holds one resident credential');

    // ---- allow passkey-only sign-in (password re-typed; the 2FA confirmation is still fresh)
    const en = await page.eval(`(async () => { ${B64} return (await post('/api/v1/account/passkeys/login', { enabled: true, password: ${JSON.stringify(cfg.password)} })).status; })()`);
    t.ok(en === 200 || en === 204, 'passwordless sign-in can be turned on', `HTTP ${en}`);

    // ---- sign in with password + passkey, through the real sign-in page
    await page.send('Network.clearBrowserCookies');
    await sleep(12000); // sign-in calls are rate limited per user
    await page.goto(cfg.origin + '/login');
    await page.eval(`(() => { const u = document.getElementById('u'), p = document.getElementById('p');
      u.value = ${JSON.stringify(cfg.user)}; p.value = ${JSON.stringify(cfg.password)};
      document.getElementById('login').requestSubmit(); })()`);
    const shown = await page.waitFor(`!![...document.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Use a passkey' && !b.hidden)`);
    t.ok(shown, 'after the password the sign-in page offers "Use a passkey"');
    if (shown) {
      await page.eval(`[...document.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Use a passkey').click()`);
      const inn = await page.waitFor(`location.pathname === '/'`, 15000);
      t.ok(inn, 'password + passkey signs in', await page.eval('location.href').catch(() => ''));
      const me = await page.eval(`fetch('/api/v1/me').then((r) => r.status)`);
      t.ok(me === 200, 'the session works after a password + passkey sign-in', `HTTP ${me}`);
    }

    // ---- sign in with the passkey alone
    await page.send('Network.clearBrowserCookies');
    await sleep(12000);
    await page.goto(cfg.origin + '/login');
    await page.eval(`[...document.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Sign in with a passkey').click()`);
    const alone = await page.waitFor(`location.pathname === '/'`, 15000);
    t.ok(alone, 'a passkey alone signs in');
    const me2 = await page.eval(`fetch('/api/v1/me').then((r) => r.status)`);
    t.ok(me2 === 200, 'the session works after a passkey-only sign-in', `HTTP ${me2}`);

    await page.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId });
    await page.send('WebAuthn.disable');
  } finally {
    await chrome.close();
    await cleanup(cfg, name, wasPasswordless).then((c) => t.ok(c, 'clean up: the test passkey is removed and the passwordless setting is back as it was'), (e) => t.ok(false, 'clean up', e.message));
  }
  return t.finish();
});

// Removes every passkey this run made and restores the passwordless setting, from a fresh API session.
async function cleanup(cfg, name, wasPasswordless) {
  const api = new Api(cfg);
  await api.signIn();
  let list = (await api.raw('GET', '/api/v1/account/passkeys')).data;
  const mine = (list?.passkeys || []).filter((p) => p.name === name || p.name.startsWith('e2e-'));
  if (mine.length) {
    await api.reauth();
    for (const p of mine) {
      const r = await api.patient('POST', `/api/v1/account/passkeys/${p.id}/delete`, { password: cfg.password });
      if (r.status >= 300) throw new Error(`removing passkey ${p.name} failed (HTTP ${r.status}: ${r.data?.error || ''})`);
    }
  }
  list = (await api.raw('GET', '/api/v1/account/passkeys')).data;
  if (list?.login && !wasPasswordless) await api.patient('POST', '/api/v1/account/passkeys/login', { enabled: false, password: cfg.password });
  list = (await api.raw('GET', '/api/v1/account/passkeys')).data;
  await api.signOut();
  return !(list.passkeys || []).some((p) => p.name.startsWith('e2e-')) && !!list.login === wasPasswordless;
}
