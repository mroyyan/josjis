#!/usr/bin/env node
// Runs the opt-in end-to-end tests one after the other (make e2e).
//
//   node tools/e2e/run.mjs              api, passkey, dialogs, mobile
//   node tools/e2e/run.mjs api          only the API-level checks (no browser)
//   node tools/e2e/run.mjs dialogs mobile
//
// See tools/e2e/README.md for the environment variables.

import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const dir = path.dirname(fileURLToPath(import.meta.url));
const all = ['api', 'passkey', 'dialogs', 'mobile'];
const want = process.argv.slice(2);
const bad = want.filter((w) => !all.includes(w));
if (bad.length) { console.error(`e2e: unknown test ${bad.join(', ')} (choose from ${all.join(', ')})`); process.exit(2); }

let failed = 0;
for (const name of want.length ? want : all) {
  console.log(`\n== ${name}`);
  const r = spawnSync(process.execPath, [path.join(dir, `${name}.mjs`)], { stdio: 'inherit' });
  if (r.status === 2) process.exit(2); // configuration problem: no point in going on
  if (r.status !== 0) failed++;
}
console.log(failed ? `\ne2e: ${failed} test file(s) failed` : '\ne2e: all passed');
process.exit(failed ? 1 : 0);
