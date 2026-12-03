// Shared helpers for the opt-in end-to-end tests: configuration, the loopback
// guard, TOTP, API sign-in, and a small Chrome DevTools Protocol client.
// Node 20+, no dependencies. Needs `google-chrome` on PATH for the browser tests.
//
// Nothing here prints the password or the TOTP secret. Error text is passed
// through redact() before it is shown.

import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';

export const UA = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36 JJE2E';
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------------------------------------------------------------- config

const LOOPBACK = new Set(['127.0.0.1', 'localhost', '[::1]', '::1']);

export function config({ host } = {}) {
  const url = new URL(process.env.PANEL_URL || 'http://127.0.0.1:8888');
  const cfg = {
    url,
    user: process.env.JJ_USER || '',
    password: process.env.JJ_PASSWORD || '',
    totp: (process.env.JJ_TOTP_SECRET || '').replace(/\s+/g, ''),
  };
  if (!LOOPBACK.has(url.hostname) && process.env.JJ_E2E_ALLOW_REMOTE !== '1') {
    fail(`refusing to run against ${url.host}: not a loopback address. Set JJ_E2E_ALLOW_REMOTE=1 only for a panel you may test (the tests sign in and change nothing permanent, but they do sign in).`);
  }
  const missing = ['JJ_USER', 'JJ_PASSWORD', 'JJ_TOTP_SECRET'].filter((k) => !process.env[k]);
  if (missing.length) fail(`set ${missing.join(', ')} (and optionally PANEL_URL, default http://127.0.0.1:8888)`);
  // Passkeys are refused on a bare IP address: use the name localhost instead.
  if (host === 'localhost' && url.hostname === '127.0.0.1') url.hostname = 'localhost';
  cfg.origin = url.origin;
  return cfg;
}

export function fail(msg) { console.error(`e2e: ${msg}`); process.exit(2); }

export function redact(text) {
  let s = String(text);
  for (const k of ['JJ_PASSWORD', 'JJ_TOTP_SECRET']) {
    const v = process.env[k];
    if (v) s = s.split(v).join('***');
  }
  return s;
}

// ---------------------------------------------------------------- TOTP

function base32(s) {
  const alpha = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const c of s.toUpperCase().replace(/=+$/, '')) {
    const i = alpha.indexOf(c);
    if (i < 0) fail('JJ_TOTP_SECRET is not base32');
    bits += i.toString(2).padStart(5, '0');
  }
  const out = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) out.push(parseInt(bits.slice(i, i + 8), 2));
  return Buffer.from(out);
}

export function totpAt(secret, step) {
  const msg = Buffer.alloc(8);
  msg.writeBigUInt64BE(BigInt(step));
  const h = crypto.createHmac('sha1', base32(secret)).update(msg).digest();
  const o = h[19] & 15;
  const n = ((h[o] & 0x7f) << 24) | (h[o + 1] << 16) | (h[o + 2] << 8) | h[o + 3];
  return String(n % 1000000).padStart(6, '0');
}

// The panel refuses a code at or before the last step it accepted (replay
// protection) and accepts one step either side of now. So each call returns a
// code for a step later than any this machine used before (remembered in a
// file, so separate test processes share it), waiting for the clock if none is left.
export async function nextCode(cfg) {
  const file = path.join(os.tmpdir(), 'jj-e2e-step-' + crypto.createHash('sha256').update((cfg.url.port || cfg.url.protocol) + cfg.user).digest('hex').slice(0, 16));
  for (;;) {
    let last = -1;
    try { last = Number(fs.readFileSync(file, 'utf8')) || -1; } catch { /* first use */ }
    const cur = Math.floor(Date.now() / 30000);
    for (const step of [cur - 1, cur, cur + 1]) {
      if (step > last) {
        fs.writeFileSync(file, String(step), { mode: 0o600 });
        if (process.env.JJ_E2E_DEBUG) console.log(`debug: using code step now${step - cur >= 0 ? '+' : ''}${step - cur} (last used ${last})`);
        return totpAt(cfg.totp, step);
      }
    }
    await sleep(2000);
  }
}

// ---------------------------------------------------------------- API

// A signed-in API client. The panel binds a session to the User-Agent, so every
// request carries the same one (and the browser tests override theirs to match).
export class Api {
  constructor(cfg) { this.cfg = cfg; this.jar = new Map(); this.csrf = ''; }

  async raw(method, p, body, extra = {}) {
    const headers = { 'User-Agent': UA, 'X-Requested-With': 'josjis', ...extra };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    if (this.csrf) headers['X-CSRF-Token'] = this.csrf;
    if (this.jar.size) headers.Cookie = [...this.jar].map(([k, v]) => `${k}=${v}`).join('; ');
    const res = await fetch(this.cfg.origin + p, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), redirect: 'manual' });
    for (const c of res.headers.getSetCookie?.() || []) {
      const [pair] = c.split(';');
      const i = pair.indexOf('=');
      const name = pair.slice(0, i).trim(), value = pair.slice(i + 1).trim();
      if (/max-age=0/i.test(c) || value === '') this.jar.delete(name); else this.jar.set(name, value);
    }
    let data = null;
    try { data = await res.json(); } catch { /* not JSON */ }
    return { status: res.status, data, retryAfter: Number(res.headers.get('retry-after')) || 0 };
  }

  // Like raw(), but waits and retries when the panel's rate limit answers 429.
  async patient(method, p, body) {
    for (let i = 0; ; i++) {
      const r = await this.raw(method, p, body);
      if ((r.status !== 429 && !r.retryAfter) || i >= 5) return r; // the panel answers 401 with Retry-After when a user is over the limit
      await sleep((r.retryAfter || 30) * 1000 + 500);
    }
  }

  // Password, then the authenticator code. Returns the session cookies for a browser.
  async signIn() {
    const a = await this.patient('POST', '/api/v1/auth/login', { username: this.cfg.user, password: this.cfg.password });
    if (a.status !== 200) throw new Error(`sign-in refused at the password step (HTTP ${a.status}: ${a.data?.error || 'no message'})`);
    let b = await this.patient('POST', '/api/v1/auth/totp', { code: await nextCode(this.cfg) });
    // The panel may have accepted a later code than this machine knows of (a person signed in meanwhile): try the next one once.
    if (b.status === 401) b = await this.patient('POST', '/api/v1/auth/totp', { code: await nextCode(this.cfg) });
    if (b.status !== 200) throw new Error(`sign-in refused at the code step (HTTP ${b.status}: ${b.data?.error || 'no message'})`);
    this.csrf = b.data.csrf;
    return [...this.jar].map(([name, value]) => ({ name, value }));
  }

  async reauth() {
    let r = await this.patient('POST', '/api/v1/auth/reauth', { code: await nextCode(this.cfg) });
    if (r.status === 401 || r.status === 403) r = await this.patient('POST', '/api/v1/auth/reauth', { code: await nextCode(this.cfg) });
    if (r.status >= 300) throw new Error(`re-confirmation refused (HTTP ${r.status})`);
  }

  async signOut() { await this.raw('POST', '/api/v1/auth/logout'); }
}

// ---------------------------------------------------------------- test runner

export function suite(name) {
  const results = [];
  const t = {
    ok(cond, what, detail) {
      results.push(!!cond);
      console.log(`${cond ? 'ok  ' : 'FAIL'} ${what}${!cond && detail ? ` (${redact(detail)})` : ''}`);
      return !!cond;
    },
    skip(what, why) { console.log(`skip ${what}: ${why}`); },
    finish() {
      const bad = results.filter((x) => !x).length;
      console.log(`${name}: ${results.length - bad}/${results.length} checks passed`);
      return bad === 0 ? 0 : 1;
    },
  };
  return t;
}

export async function main(fn) {
  try { process.exitCode = await fn(); } catch (e) { console.error(`e2e: ${redact(e && e.stack || e)}`); process.exitCode = 1; }
}

// ---------------------------------------------------------------- WebSocket (client only)

function wsConnect(urlStr) {
  const u = new URL(urlStr);
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64');
    const req = http.request({ host: u.hostname, port: u.port, path: u.pathname + u.search, headers: { Connection: 'Upgrade', Upgrade: 'websocket', 'Sec-WebSocket-Key': key, 'Sec-WebSocket-Version': '13' } });
    req.on('error', reject);
    req.on('upgrade', (res, socket, head) => {
      const ws = { onmessage: null, onclose: null, send(text) {
        const p = Buffer.from(text), n = p.length, mask = crypto.randomBytes(4);
        const hdr = n < 126 ? Buffer.from([0x81, 0x80 | n]) : n < 65536 ? Buffer.from([0x81, 0x80 | 126, n >> 8, n & 255]) : (() => { const b = Buffer.alloc(10); b[0] = 0x81; b[1] = 0x80 | 127; b.writeBigUInt64BE(BigInt(n), 2); return b; })();
        const body = Buffer.from(p); for (let i = 0; i < n; i++) body[i] ^= mask[i & 3];
        socket.write(Buffer.concat([hdr, mask, body]));
      }, close() { socket.destroy(); } };
      let buf = Buffer.from(head), frag = [];
      const pump = () => {
        for (;;) {
          if (buf.length < 2) return;
          const op = buf[0] & 15, fin = !!(buf[0] & 0x80);
          let len = buf[1] & 127, off = 2;
          if (len === 126) { if (buf.length < 4) return; len = buf.readUInt16BE(2); off = 4; }
          else if (len === 127) { if (buf.length < 10) return; len = Number(buf.readBigUInt64BE(2)); off = 10; }
          if (buf.length < off + len) return;
          const payload = buf.subarray(off, off + len);
          buf = buf.subarray(off + len);
          if (op === 8) { socket.destroy(); return; }
          if (op === 9) continue; // ping: Chrome does not send them on this socket
          frag.push(payload);
          if (fin) { const text = Buffer.concat(frag).toString('utf8'); frag = []; ws.onmessage?.(text); }
        }
      };
      socket.on('data', (d) => { buf = Buffer.concat([buf, d]); pump(); });
      socket.on('close', () => ws.onclose?.());
      socket.on('error', () => {});
      pump();
      resolve(ws);
    });
    req.end();
  });
}

// ---------------------------------------------------------------- Chrome / CDP

export class Chrome {
  static async launch({ width = 1280, height = 900, mobile = false } = {}) {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'jj-e2e-chrome-'));
    const args = ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${dir}`, '--disable-gpu', '--no-first-run', '--no-default-browser-check', '--disable-extensions', `--window-size=${width},${height}`, 'about:blank'];
    if (process.env.JJ_E2E_NO_SANDBOX === '1' || (process.getuid && process.getuid() === 0)) args.unshift('--no-sandbox');
    const proc = spawn(process.env.JJ_E2E_CHROME || 'google-chrome', args, { stdio: ['ignore', 'ignore', 'pipe'] });
    const c = new Chrome(proc, dir);
    const endpoint = await new Promise((resolve, reject) => {
      let err = '';
      const t = setTimeout(() => reject(new Error('Chrome did not start in 20 seconds')), 20000);
      proc.on('error', (e) => { clearTimeout(t); reject(new Error(`cannot start google-chrome: ${e.message}`)); });
      proc.on('exit', (code) => { clearTimeout(t); reject(new Error(`Chrome exited (${code}) ${err.slice(-300)}`)); });
      proc.stderr.on('data', (d) => {
        err += d;
        const m = /DevTools listening on (ws:\/\/\S+)/.exec(err);
        if (m) { clearTimeout(t); resolve(m[1]); }
      });
    });
    c.ws = await wsConnect(endpoint);
    c.ws.onmessage = (t) => c.onMessage(JSON.parse(t));
    return c;
  }

  constructor(proc, dir) { this.proc = proc; this.dir = dir; this.id = 0; this.pending = new Map(); this.listeners = []; }

  onMessage(m) {
    if (m.id && this.pending.has(m.id)) {
      const { resolve, reject } = this.pending.get(m.id);
      this.pending.delete(m.id);
      return m.error ? reject(new Error(`${m.error.message}`)) : resolve(m.result);
    }
    for (const l of this.listeners) l(m);
  }

  send(method, params = {}, sessionId) {
    const id = ++this.id;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }

  async page() {
    const { targetId } = await this.send('Target.createTarget', { url: 'about:blank' });
    const { sessionId } = await this.send('Target.attachToTarget', { targetId, flatten: true });
    const p = new Page(this, sessionId);
    await p.send('Page.enable'); await p.send('Runtime.enable'); await p.send('Network.enable');
    return p;
  }

  async close() {
    try { this.ws?.close(); } catch { /* already closed */ }
    this.proc.removeAllListeners('exit');
    this.proc.kill();
    await sleep(200);
    fs.rmSync(this.dir, { recursive: true, force: true });
  }
}

export class Page {
  constructor(chrome, sessionId) { this.chrome = chrome; this.sessionId = sessionId; this.status = 0; this.url = '';
    chrome.listeners.push((m) => {
      if (m.sessionId !== sessionId) return;
      if (m.method === 'Network.responseReceived' && m.params.type === 'Document') { this.status = m.params.response.status; this.url = m.params.response.url; }
      if (m.method === 'Page.loadEventFired') this._loaded?.();
    });
  }
  send(method, params) { return this.chrome.send(method, params, this.sessionId); }

  // Makes the browser look like the API client: same User-Agent, the session cookies.
  async useSession(origin, cookies, ua = UA) {
    await this.send('Network.setUserAgentOverride', { userAgent: ua });
    const u = new URL(origin);
    for (const c of cookies) {
      const r = await this.send('Network.setCookie', { name: c.name, value: c.value, url: origin, path: '/', httpOnly: true, secure: u.protocol === 'https:', sameSite: 'Lax' });
      if (!r.success) throw new Error(`the browser refused cookie ${c.name}`);
    }
  }

  async goto(url, timeout = 20000) {
    this.status = 0;
    const loaded = new Promise((resolve, reject) => { this._loaded = resolve; setTimeout(() => reject(new Error(`timeout loading ${url}`)), timeout); });
    const r = await this.send('Page.navigate', { url });
    if (r.errorText) throw new Error(`${url}: ${r.errorText}`);
    await loaded;
    await sleep(300);
    return this.status;
  }

  async eval(expression) {
    const r = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (r.exceptionDetails) throw new Error(redact(r.exceptionDetails.exception?.description || r.exceptionDetails.text));
    return r.result.value;
  }

  async waitFor(expression, timeout = 10000) {
    const end = Date.now() + timeout;
    while (Date.now() < end) {
      try { if (await this.eval(expression)) return true; } catch { /* page is changing */ }
      await sleep(150);
    }
    return false;
  }

  async screenshot(file) {
    const r = await this.send('Page.captureScreenshot', { format: 'png' });
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, Buffer.from(r.data, 'base64'));
  }

  // Types text into the focused element, one key at a time (like a person).
  async type(text) { await this.send('Input.insertText', { text }); }
  async mobile(width, height) {
    await this.send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile: true });
    await this.send('Emulation.setTouchEmulationEnabled', { enabled: true });
  }
}
