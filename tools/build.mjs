#!/usr/bin/env node
// One entry point for the web UI build (`make ui`). It runs the three steps in
// order, each in its own process, stops at the first failure, and works in
// staging folders so a failed or interrupted build never leaves half a result:
//
//   design/.build-ui       uibuild.mjs + fonts      -> design/build
//   design/.build-static   livepages.mjs            -> internal/web/static
//
// Why the old chain failed: uibuild.mjs deletes design/build, fonts.css and the
// downloaded fonts included, so fonts.mjs (network) had to succeed on every run
// and livepages.mjs died with "fonts.css missing" whenever it did not, or when a
// step started while another was still writing. livepages also created and then
// deleted static/ui/ui.css in the real tree, so an interrupted run left it behind.
// Here the fonts are reused from the last build (or the committed copy) and only
// downloaded when missing or when --fonts is given.
//
//   node tools/build.mjs [--fonts]

import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

process.chdir(path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..'));
const refreshFonts = process.argv.includes('--fonts');
const UI = 'design/build', UI_TMP = 'design/.build-ui';
const ST = 'internal/web/static', ST_TMP = 'design/.build-static';

const die = (m) => { console.error(`build: ${m}`); process.exit(1); };
const rm = (p) => fs.rmSync(p, { recursive: true, force: true });
const isFile = (p) => fs.existsSync(p) && fs.statSync(p).isFile();
function step(name, script, args = [], env = {}) {
  console.log(`build: ${name}`);
  const r = spawnSync(process.execPath, [script, ...args], { stdio: 'inherit', env: { ...process.env, ...env } });
  if (r.error) die(`${name}: ${r.error.message}`);
  if (r.status !== 0) die(`${name} failed (exit ${r.status ?? r.signal})`);
}

rm(UI_TMP); rm(ST_TMP);
try {
  step('uibuild', 'tools/uibuild.mjs', [], { JJ_UI_OUT: UI_TMP });

  // Fonts: reuse the previous result; download only when none exists.
  const cached = [UI, path.join(ST, 'ui')].find((d) => isFile(path.join(d, 'fonts.css')) && fs.existsSync(path.join(d, 'fonts')));
  if (refreshFonts || !cached) step('fonts', 'tools/fonts.mjs', [UI_TMP]);
  else {
    console.log(`build: fonts reused from ${cached}`);
    fs.copyFileSync(path.join(cached, 'fonts.css'), path.join(UI_TMP, 'fonts.css'));
    fs.cpSync(path.join(cached, 'fonts'), path.join(UI_TMP, 'fonts'), { recursive: true });
  }
  for (const f of ['ui.css', 'fonts.css']) if (!isFile(path.join(UI_TMP, f))) die(`${UI_TMP}/${f} was not produced`);

  step('livepages', 'tools/livepages.mjs', [], { JJ_UI_SRC: UI_TMP, JJ_STATIC_OUT: ST_TMP });
  if (fs.existsSync(path.join(ST_TMP, 'ui', 'ui.css'))) die('livepages left ui/ui.css behind');
  for (const f of ['index.html', 'login.html', 'ui/fonts.css']) if (!isFile(path.join(ST_TMP, f))) die(`${f} was not produced`);

  // Publish. design/build is replaced as a whole; static files are written one by
  // one through a temporary name and renamed, and only when the content changed.
  rm(UI); fs.renameSync(UI_TMP, UI);
  let changed = 0;
  (function sync(from, to) {
    fs.mkdirSync(to, { recursive: true });
    for (const e of fs.readdirSync(from, { withFileTypes: true })) {
      const s = path.join(from, e.name), d = path.join(to, e.name);
      if (e.isDirectory()) { sync(s, d); continue; }
      const data = fs.readFileSync(s);
      if (isFile(d) && fs.readFileSync(d).equals(data)) continue;
      fs.writeFileSync(d + '.tmp', data); fs.renameSync(d + '.tmp', d); changed++;
    }
  })(ST_TMP, ST);
  rm(path.join(ST, 'ui', 'ui.css'));
  console.log(`build: ok (${changed} files written)`);
} finally {
  rm(UI_TMP); rm(ST_TMP);
}
