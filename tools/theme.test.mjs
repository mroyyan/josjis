// node --test tools/theme.test.mjs
import test from 'node:test';
import assert from 'node:assert/strict';
import { LIGHT, themify, tokens, norm, contrast } from './theme.mjs';

test('colour literals become theme properties', () => {
  const used = new Map(), missing = new Set();
  const out = themify('.a{color:#F4F2EC;border:1px solid #2C2C32;background:#1B1B1F}', used, missing);
  assert.equal(out, '.a{color:var(--jj-fg-f4f2ec);border:1px solid var(--jj-bd-2c2c32);background:var(--jj-bg-1b1b1f)}');
  assert.equal(missing.size, 0);
  const t = tokens(used);
  assert.match(t, /:root\{[^}]*--jj-fg-f4f2ec:#F4F2EC/);
  assert.match(t, /:root\[data-theme="light"\]\{[^}]*--jj-fg-f4f2ec:#17171a/);
});

test('text on a surface that does not change keeps its colour', () => {
  const used = new Map(), missing = new Set();
  assert.equal(themify('.b{background:#111;color:#F4F2EC}', used, missing), '.b{background:#111;color:#F4F2EC}');
  assert.equal(themify('.c{background:#CFFF4A;border-color:#CFFF4A;color:#111}', used, missing), '.c{background:#CFFF4A;border-color:#CFFF4A;color:#111}');
});

test('hand-written theme rules and unknown colours', () => {
  const used = new Map(), missing = new Set();
  const css = ':root[data-theme="light"] .x{background:#123456}';
  assert.equal(themify(css, used, missing), css);
  themify('.y{color:#123456}', used, missing);
  assert.deepEqual([...missing], ['fg-123456 (.y)']);
});

test('colours are normalised', () => {
  assert.equal(norm('#111'), '111111');
  assert.equal(norm('rgba(0, 0, 0, .5)'), '00000080');
  assert.equal(norm('rgb(207,255,74)'), 'cfff4a');
});

// Light text colours meet WCAG AA (4.5:1) on the light page, cards and boxes.
test('light text contrast', () => {
  const surfaces = ['#ffffff', '#f1efe8', '#faf9f6', '#f4f2ec', '#ecebe4'];
  const notText = new Set(['fg-34343b', 'fg-26262b', 'fg-55555c']); // chart bars, grid lines, separators
  const onOwnSurface = { 'fg-111111': '#cfff4a', 'fg-0e0e10': '#cfff4a', 'fg-1a0b09': LIGHT['bg-ff8a7a'], 'fg-ffd9d4': LIGHT['bg-3b1512'] };
  for (const [k, v] of Object.entries(LIGHT)) {
    if (!k.startsWith('fg-') || notText.has(k)) continue;
    const list = onOwnSurface[k] ? [onOwnSurface[k]] : surfaces;
    for (const s of list) assert.ok(contrast(v, s) >= 4.5, `${k} ${v} on ${s}: ${contrast(v, s).toFixed(2)}`);
  }
  assert.ok(contrast(LIGHT['fg-55555c'], '#ffffff') >= 4.5);
});

// Focus and field borders stay visible (3:1, WCAG 1.4.11).
test('light focus and field borders', () => {
  for (const k of ['bd-cfff4a', 'bd-555555', 'bd-5a5a62', 'bd-111111', 'bd-f4f2ec']) {
    for (const s of ['#ffffff', '#f1efe8']) assert.ok(contrast(LIGHT[k], s) >= 3, `${k} on ${s}`);
  }
});
