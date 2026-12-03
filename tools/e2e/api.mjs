#!/usr/bin/env node
// The parts that need no browser: sign-in over the API, sessions, security
// headers and sign-out. This is what the e2e workflow runs on a plain runner.
//
//   JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=... node tools/e2e/api.mjs

import { Api, UA, config, main, suite } from './lib.mjs';

main(async () => {
  const cfg = config();
  const t = suite('api');

  const anon = new Api(cfg);
  t.ok((await anon.raw('GET', '/api/v1/me')).status === 401, 'an anonymous request to /api/v1/me is refused');
  const health = await fetch(cfg.origin + '/healthz', { headers: { 'User-Agent': UA } });
  t.ok(health.status === 200, '/healthz answers', `HTTP ${health.status}`);

  const login = await fetch(cfg.origin + '/login', { headers: { 'User-Agent': UA } });
  const csp = login.headers.get('content-security-policy') || '';
  t.ok(login.status === 200 && /default-src 'none'|default-src 'self'/.test(csp) && !/unsafe-inline/.test(csp), 'the sign-in page is served with a strict Content-Security-Policy', csp);

  const bad = new Api(cfg);
  t.ok((await bad.raw('POST', '/api/v1/auth/login', { username: cfg.user, password: 'not-the-password-0000' })).status === 401, 'a wrong password is refused');

  const api = new Api(cfg);
  await api.signIn();
  const me = await api.raw('GET', '/api/v1/me');
  t.ok(me.status === 200 && me.data?.user?.username === cfg.user, 'signed in with password and code; /api/v1/me names the user');
  const noCsrf = await fetch(cfg.origin + '/api/v1/auth/logout', { method: 'POST', headers: { 'User-Agent': UA, 'X-Requested-With': 'josjis', Cookie: [...api.jar].map(([k, v]) => `${k}=${v}`).join('; ') } });
  t.ok(noCsrf.status === 403, 'a state-changing request without the CSRF token is refused', `HTTP ${noCsrf.status}`);
  const sessions = await api.raw('GET', '/api/v1/account/sessions');
  t.ok(sessions.status === 200, 'the session list loads');
  for (const p of ['/', '/sites', '/components', '/account', '/logs']) {
    const r = await fetch(cfg.origin + p, { headers: { 'User-Agent': UA, Cookie: [...api.jar].map(([k, v]) => `${k}=${v}`).join('; ') }, redirect: 'manual' });
    t.ok(r.status === 200, `${p} loads when signed in`, `HTTP ${r.status}`);
  }
  // A second session: used from another User-Agent it must be refused.
  const second = new Api(cfg);
  await second.signIn();
  const elsewhere = await fetch(cfg.origin + '/api/v1/me', { headers: { 'User-Agent': 'something-else', Cookie: [...second.jar].map(([k, v]) => `${k}=${v}`).join('; ') } });
  t.ok(elsewhere.status === 401, 'a session does not work with another User-Agent', `HTTP ${elsewhere.status}`);
  await api.signOut();
  t.ok((await api.raw('GET', '/api/v1/me')).status === 401, 'after sign-out the session no longer works');
  return t.finish();
});
