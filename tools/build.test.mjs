// Checks that the UI build is deterministic: two builds in a row give
// byte-identical output and leave no stray file behind.
//
//   node --test tools/build.test.mjs      (or: make ui-check)

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function hashTree(dir) {
  const h = {};
  (function walk(d) {
    for (const e of fs.readdirSync(d, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else h[path.relative(root, p)] = crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex');
    }
  })(path.join(root, dir));
  return h;
}
const snapshot = () => ({ ...hashTree('design/build'), ...hashTree('internal/web/static') });
function build() {
  const r = spawnSync(process.execPath, [path.join(root, 'tools/build.mjs')], { cwd: root, encoding: 'utf8' });
  assert.equal(r.status, 0, `build failed:\n${r.stdout}\n${r.stderr}`);
}

test('two builds give byte-identical output and no stray files', () => {
  build();
  const first = snapshot();
  build();
  const second = snapshot();
  assert.deepEqual(Object.keys(second), Object.keys(first), 'the set of files changed between builds');
  for (const k of Object.keys(first)) assert.equal(second[k], first[k], `${k} differs between builds`);
  assert.ok(!fs.existsSync(path.join(root, 'internal/web/static/ui/ui.css')), 'stray internal/web/static/ui/ui.css');
  for (const d of ['design/.build-ui', 'design/.build-static']) assert.ok(!fs.existsSync(path.join(root, d)), `${d} left behind`);
  assert.ok(first['design/build/fonts.css'] && first['internal/web/static/ui/fonts.css'], 'fonts.css missing');
});

test('a failing step stops the build with a non-zero exit', () => {
  const r = spawnSync(process.execPath, [path.join(root, 'tools/livepages.mjs')], {
    cwd: root, encoding: 'utf8', env: { ...process.env, JJ_UI_SRC: 'design/does-not-exist', JJ_STATIC_OUT: 'design/.build-static' },
  });
  assert.notEqual(r.status, 0);
  assert.match(r.stderr, /missing/);
  assert.ok(!fs.existsSync(path.join(root, 'design/.build-static/ui')), 'wrote output despite missing input');
});
