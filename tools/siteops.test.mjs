// The site removal dialog: the request carries delete_files only when the box
// was ticked, and nothing is sent when the dialog is cancelled.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const src = fs.readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), 'src', 'siteops.js'), 'utf8');

function load(answer) {
  const sent = [];
  const asked = [];
  const J = {
    ask: (o) => { asked.push(o); return Promise.resolve(answer); },
    withCode: (fn) => fn(),
    csrf: () => 'tok',
    toast: () => {},
    go: () => {},
    el: () => ({}),
  };
  const window = { JJ: J };
  const fetch = (url, opts) => {
    sent.push({ url, opts });
    return Promise.resolve({ status: 200, json: () => Promise.resolve({ result: 'removed' }) });
  };
  vm.runInNewContext(src, { window, fetch, document: {}, JSON, Object, String, Promise, setTimeout });
  return { site: window.JJSite, sent, asked };
}

const tick = () => new Promise((r) => setTimeout(r, 10));

test('unticked: no body, the removal of today', async () => {
  const { site, sent, asked } = load({ checked: false });
  site.confirmRemove({ domain: 'a.example.com' });
  await tick();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].opts.method, 'DELETE');
  assert.equal(sent[0].url, '/api/v1/sites/a.example.com');
  assert.equal(sent[0].opts.body, undefined);
  assert.ok(asked[0].check && /cannot be undone/.test(asked[0].check));
  assert.ok(/backups and databases are never deleted/i.test(asked[0].text));
});

test('ticked: the body is exactly {"delete_files":true}', async () => {
  const { site, sent } = load({ checked: true });
  site.confirmRemove({ domain: 'a.example.com' });
  await tick();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].opts.body, '{"delete_files":true}');
  assert.equal(sent[0].opts.headers['Content-Type'], 'application/json');
});

test('an older confirmation answer (true) sends no body', async () => {
  const { site, sent } = load(true);
  site.confirmRemove({ domain: 'a.example.com' });
  await tick();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].opts.body, undefined);
});

test('cancelled: nothing is sent', async () => {
  const { site, sent } = load(false);
  site.confirmRemove({ domain: 'a.example.com' });
  await tick();
  assert.equal(sent.length, 0);
});

test('the parts that were kept are named with their reason', () => {
  const { site } = load(false);
  assert.deepEqual(Array.from(site.keptParts({ folder: 'deleted', user: 'kept: userdel failed', logs: 'nothing to delete' })), ['system user: userdel failed']);
  assert.deepEqual(Array.from(site.keptParts(undefined)), []);
});
