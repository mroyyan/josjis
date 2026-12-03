#!/usr/bin/env node
// Downloads the three typefaces used by the design from Google Fonts (the
// official distribution point) and writes fonts.css that points at local files.
// All three are licensed under the SIL Open Font License 1.1.
//
//   node tools/fonts.mjs <output-dir>

import fs from 'node:fs';
import path from 'node:path';

const out = process.argv[2] || 'design/build';
fs.mkdirSync(path.join(out, 'fonts'), { recursive: true });

const families = [
  'family=Bricolage+Grotesque:opsz,wght@12..96,500;12..96,700;12..96,800',
  'family=DM+Sans:wght@400;500;700',
  'family=DM+Mono:wght@400;500',
];
const url = `https://fonts.googleapis.com/css2?${families.join('&')}&display=swap`;
const fail = (e) => { console.error(`fonts: cannot download the typefaces (${e.message}). The build needs network the first time; later builds reuse the copy in design/build or internal/web/static/ui.`); process.exit(1); };
const res = await fetch(url, { headers: { 'User-Agent': 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/120 Safari/537.36' } }).catch(fail);
if (!res.ok) throw new Error(`css: ${res.status}`);
const css = await res.text();

// Keep only the latin subset, which covers the panel's text.
const blocks = [...css.matchAll(/\/\*\s*([\w-]+)\s*\*\/\s*(@font-face\s*\{[^}]*\})/g)]
  .filter((m) => m[1] === 'latin')
  .map((m) => m[2]);

let result = '';
const seen = new Map();
for (const b of blocks) {
  const family = /font-family:\s*'([^']+)'/.exec(b)[1];
  const weight = /font-weight:\s*([^;]+);/.exec(b)[1].trim().replace(/\s+/g, '-');
  const style = /font-style:\s*(\w+)/.exec(b)[1];
  const src = /url\((https:[^)]+\.woff2)\)/.exec(b)[1];
  let file = seen.get(src);
  if (!file) {
    file = `${family.replace(/\s+/g, '')}-${weight}-${style}.woff2`;
    const r = await fetch(src);
    if (!r.ok) throw new Error(`font ${src}: ${r.status}`);
    fs.writeFileSync(path.join(out, 'fonts', file), Buffer.from(await r.arrayBuffer()));
    seen.set(src, file);
  }
  result += b.replace(src, `fonts/${file}`).replace(/\n\s*/g, ' ') + '\n';
}
fs.writeFileSync(path.join(out, 'fonts.css'), result);
fs.writeFileSync(path.join(out, 'fonts', 'LICENSE.md'),
  `# Fonts

Bricolage Grotesque, DM Sans and DM Mono.
Source: https://fonts.google.com (latin subset, woff2).
License: SIL Open Font License 1.1, https://openfontlicense.org
`);
console.log(`fonts: ${seen.size} files, ${blocks.length} faces`);
