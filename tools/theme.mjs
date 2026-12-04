// The light theme. The panel is drawn dark (the design's dark screens and the
// hand-written CSS use literal colours). Instead of keeping two copies of every
// rule, the build (tools/livepages.mjs) rewrites each colour of the final CSS
// into a custom property named after what it paints and its dark value:
//
//   color: #8C8C94            ->  color: var(--jj-fg-8c8c94)
//   border: 1px solid #2C2C32 ->  border: 1px solid var(--jj-bd-2c2c32)
//
// The dark value is the default (on :root); LIGHT below gives the light value,
// used when <html data-theme="light"> (set by static/theme.js before the first
// paint). A colour the table does not know stops the build: add its light value.
//
// Kinds: fg = text and strokes (color, fill, stroke...), needs 4.5:1 for text;
// bd = borders, outlines, shadows and other graphics; bg = backgrounds.
//
// Two kinds of rule are left as they are:
//  * a rule that paints a background which is the same in both themes (lime,
//    #111, the coloured tiles): its text and borders sit on that surface;
//  * a rule whose selector mentions data-theme: a hand-written override
//    (tools/css/theme.css).

export const LIGHT = {
  // ---- text
  'fg-111111': '#111111', // text on lime and on the coloured tiles
  'fg-0e0e10': '#0e0e10',
  'fg-f4f2ec': '#17171a', // primary text
  'fg-f2f2f4': '#17171a',
  'fg-ffffff': '#17171a',
  'fg-e6e6e6': '#26262b',
  'fg-d8d8dc': '#2e2e33',
  'fg-d7d7db': '#2e2e33',
  'fg-d0d0d5': '#2e2e33',
  'fg-c9c9c9': '#3a3a40',
  'fg-c9c9ce': '#3a3a40',
  'fg-c8c8ce': '#3f3f46',
  'fg-bdbdbd': '#4a4a4f',
  'fg-b9b9c0': '#4a4a52',
  'fg-b8b8be': '#4a4a52',
  'fg-a8a8ae': '#55555c',
  'fg-a8a8b0': '#55555d',
  'fg-9a9aa2': '#5a5a62',
  'fg-8c8c94': '#5c5c64', // muted text
  'fg-777777': '#606067',
  'fg-6e6e76': '#63636b',
  'fg-55555c': '#6e6e76', // separators and placeholders, not text to read
  'fg-34343b': '#d6d3ca', // empty chart bar
  'fg-26262b': '#e4e1d8', // chart grid lines
  'fg-cfff4a': '#3f6212', // lime text becomes a dark olive
  'fg-ff8a7a': '#b42318', // red
  'fg-ffd9d4': '#7a1a10',
  'fg-b42318': '#b42318',
  'fg-1a0b09': '#ffffff', // text on the red confirm button
  'fg-ffc76a': '#8a5300', // amber
  'fg-e8b04a': '#8a5300',
  'fg-f2c14e': '#7a5a00',
  'fg-ffe27a': '#7a6200',
  'fg-9fd8ff': '#0a5e95', // blue
  'fg-9ed8ff': '#0a5e95',
  'fg-b4a0ff': '#5b3fc4', // purple
  'fg-cbb9ff': '#5b3fc4',
  'fg-b79cff': '#5b3fc4',
  'fg-ff9f6b': '#9a3f0f', // orange

  // ---- backgrounds
  'bg-cfff4a': '#cfff4a', // lime stays lime (with #111 text)
  'bg-ddff7a': '#c4f53a',
  'bg-111111': '#111111',
  'bg-000000': '#faf9f6', // log and code boxes
  'bg-ff9f6b': '#ff9f6b',
  'bg-b79cff': '#b79cff',
  'bg-b8a0ff': '#b8a0ff',
  'bg-b4a0ff': '#6b4fd8',
  'bg-ffe27a': '#ffe27a',
  'bg-9fd8ff': '#9fd8ff',
  'bg-08080a': '#e6e3da', // behind the side menu
  'bg-0a0a0c': '#e6e3da',
  'bg-0b0b0d': '#faf9f6',
  'bg-151519': '#f1efe9',
  'bg-0e0e10': '#f1efe8', // the page
  'bg-131317': '#f4f2ec', // the page panel next to the side menu
  'bg-151518': '#ffffff', // chart plot
  'bg-17171b': '#d9d6cc', // side menu hover
  'bg-1b1b1b': '#ffffff',
  'bg-1b1b1f': '#ffffff', // cards, menus, dialogs
  'bg-1e1e22': '#ffffff',
  'bg-202024': '#f4f2ec',
  'bg-232327': '#faf9f6',
  'bg-232328': '#faf9f6',
  'bg-26262b': '#ecebe4', // chips, hover, skeletons
  'bg-28282e': '#f1efe8',
  'bg-2a2a2a': '#e9e6dd',
  'bg-2a2a30': '#e9e6dd',
  'bg-2c2c32': '#e3e0d6',
  'bg-2e2e35': '#e3e0d6',
  'bg-34343a': '#e3e0d6', // bar tracks
  'bg-3a3a42': '#c9c6bc',
  'bg-3b1512': '#fdecea', // error note
  'bg-4fbf67': '#1f9d55',
  'bg-55555e': '#a9a69c',
  'bg-5a5a62': '#a3a3ab',
  'bg-8a8a8a': '#8a8a8a',
  'bg-8a8a92': '#8a8a92',
  'bg-8c8c94': '#8c8c94',
  'bg-e0603a': '#d0472a',
  'bg-ff8a7a': '#c8341f', // red button, outage bar
  'bg-ffa091': '#a82a18',
  'bg-ffc76a': '#d08a00', // amber icon, warning bar
  'bg-0e0e10cc': 'rgba(241, 239, 232, .8)',
  'bg-0e0e10e6': 'rgba(241, 239, 232, .9)',
  'bg-131317eb': 'rgba(244, 242, 236, .92)',
  'bg-00000099': 'rgba(17, 17, 17, .35)', // dialog backdrop
  'bg-0000008c': 'rgba(17, 17, 17, .3)',
  'bg-cfff4a0f': 'rgba(77, 124, 15, .06)',
  'bg-cfff4a14': 'rgba(77, 124, 15, .08)',
  'bg-cfff4a1f': 'rgba(77, 124, 15, .12)',
  'bg-cfff4a24': 'rgba(77, 124, 15, .13)',
  'bg-ff8a7a14': 'rgba(200, 52, 31, .07)',
  'bg-ff8a7a1a': 'rgba(200, 52, 31, .08)',
  'bg-ff8a7a29': 'rgba(200, 52, 31, .12)',
  'bg-ffbe501f': 'rgba(208, 138, 0, .12)',
  'bg-ffbe5029': 'rgba(208, 138, 0, .16)',
  'bg-b4a0ff2e': 'rgba(91, 63, 196, .12)',

  // ---- borders, outlines, shadows and other graphics (3:1 where they carry meaning)
  'bd-111111': '#111111',
  'bd-f4f2ec': '#17171a',
  'bd-cfff4a': '#4d7c0f', // focus and "selected" borders: lime is invisible on white
  'bd-ddff7a': '#3f6212',
  'bd-bdbdbd': '#55555c',
  'bd-1f1f24': '#d9d6cc',
  'bd-202026': '#d9d6cc',
  'bd-222226': '#ecebe4',
  'bd-26262b': '#e4e1d8',
  'bd-2a2a30': '#dddad0',
  'bd-2c2c32': '#dddad0', // card borders
  'bd-34343a': '#dddad0',
  'bd-34343b': '#cfcbc1',
  'bd-3a3a40': '#c4c1b7',
  'bd-3a3a42': '#c4c1b7',
  'bd-4a4a52': '#bcb9af',
  'bd-555555': '#8a877f', // field borders
  'bd-5a5a62': '#8a877f',
  'bd-ff8a7a': '#c8341f',
  'bd-ffa091': '#a82a18',
  'bd-7a2e27': '#e3a59c',
  'bd-5a2a25': '#e8b4ac',
  'bd-b42318': '#f0b4ab',
  'bd-5a4a1e': '#d9c27a',
  'bd-3b4a1a': '#a9c46a',
  'bd-00000040': 'rgba(0, 0, 0, .12)',
  'bd-00000080': 'rgba(0, 0, 0, .12)',
  'bd-0000008c': 'rgba(0, 0, 0, .14)',
  'bd-cfff4a2e': 'rgba(77, 124, 15, .35)',
  'bd-cfff4a59': 'rgba(77, 124, 15, .45)',
  // custom properties holding a dot colour (site kinds)
  'bd-ff8ac0': '#c2185b',
  'bd-9ed8ff': '#0a78bd',
  'bd-ff9f6b': '#d1570f',
  'bd-b79cff': '#7c5ce6',
};

// Colours of SVG presentation attributes (fill="..." / stroke="...") in the
// pages and scripts. Those on lime or #111 are left alone; these follow the theme.
export const SVG_ATTR = { stroke: ['#F4F2EC'] };

const COLOUR = /#[0-9a-fA-F]{8}\b|#[0-9a-fA-F]{6}\b|#[0-9a-fA-F]{3}\b|rgba?\([^)]*\)/g;

function hex2(n) { return Math.max(0, Math.min(255, Math.round(n))).toString(16).padStart(2, '0'); }

// norm turns a colour literal into a lower-case hex key: rrggbb, or rrggbbaa when
// it is not opaque.
export function norm(c) {
  c = c.trim().toLowerCase();
  if (c[0] === '#') {
    let h = c.slice(1);
    if (h.length === 3) h = h.split('').map((x) => x + x).join('');
    if (h.length === 8 && h.endsWith('ff')) h = h.slice(0, 6);
    return h;
  }
  const p = c.replace(/^rgba?\(/, '').replace(/\)$/, '').split(/[\s,/]+/).filter(Boolean);
  let h = hex2(+p[0]) + hex2(+p[1]) + hex2(+p[2]);
  if (p.length > 3) {
    const a = p[3].endsWith('%') ? parseFloat(p[3]) / 100 : parseFloat(p[3]);
    if (a < 1) h += hex2(a * 255);
  }
  return h;
}

export function kindOf(prop) {
  if (/^(color|fill|stroke|caret-color|text-decoration|-webkit-text-fill-color|text-shadow|column-rule|stop-color)/.test(prop)) return 'fg';
  if (/^background/.test(prop)) return 'bg';
  return 'bd'; // borders, outlines, shadows, accent-color, scrollbar-color, custom properties
}

// Surfaces that look the same in both themes (lime, #111, the coloured tiles).
export const FIXED = ['cfff4a', 'ddff7a', '111111', 'ff9f6b', 'b79cff', 'b8a0ff', 'ffe27a', '9fd8ff'];
const fixedBg = (key) => key.startsWith('bg-') && FIXED.includes(key.slice(3));

// themify rewrites the colours of one style sheet. used collects key -> dark
// literal; missing collects keys without a light value.
export function themify(css, used, missing) {
  return css.replace(/([^{}]*)\{([^{}]*)\}/g, (all, sel, body) => {
    if (!COLOUR.test(body)) return all;
    COLOUR.lastIndex = 0;
    if (/data-theme/.test(sel)) return all;
    const decls = body.split(';');
    const fixed = decls.some((d) => {
      const i = d.indexOf(':');
      if (i < 0 || kindOf(d.slice(0, i).trim().toLowerCase()) !== 'bg') return false;
      return (d.slice(i + 1).match(COLOUR) || []).some((c) => fixedBg('bg-' + norm(c)));
    });
    const out = decls.map((d) => {
      const i = d.indexOf(':');
      if (i < 0) return d;
      const prop = d.slice(0, i).trim().toLowerCase();
      const kind = kindOf(prop);
      if (fixed && kind !== 'bg') return d;
      return d.slice(0, i + 1) + d.slice(i + 1).replace(COLOUR, (c) => {
        const key = kind + '-' + norm(c);
        if (fixed && fixedBg(key)) return c;
        if (LIGHT[key] === undefined) { missing.add(key + ' (' + sel.trim().slice(0, 80) + ')'); return c; }
        if (!used.has(key)) used.set(key, c);
        return `var(--jj-${key})`;
      });
    });
    return sel + '{' + out.join(';') + '}';
  });
}

// tokens is the style sheet that defines every used property for both themes.
export function tokens(used) {
  const keys = [...used.keys()].sort();
  const dark = keys.map((k) => `--jj-${k}:${used.get(k)}`).join(';');
  const light = keys.map((k) => `--jj-${k}:${LIGHT[k]}`).join(';');
  return `/* Theme colours (generated by tools/theme.mjs). */\n:root{${dark}}\n:root[data-theme="light"]{${light}}\n`;
}

// svgRules makes SVG presentation attributes follow the theme.
export function svgRules(used) {
  let out = '';
  for (const [attr, list] of Object.entries(SVG_ATTR)) {
    for (const c of list) {
      const key = 'fg-' + norm(c);
      if (!used.has(key)) used.set(key, c);
      out += `[${attr}="${c}" i]{${attr}:var(--jj-${key})}\n`;
    }
  }
  return out;
}

// WCAG contrast ratio of two #rrggbb colours.
export function contrast(a, b) {
  const lum = (h) => {
    h = norm(h);
    const v = [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16) / 255).map((x) => (x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4));
    return 0.2126 * v[0] + 0.7152 * v[1] + 0.0722 * v[2];
  };
  const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p);
  return (x + 0.05) / (y + 0.05);
}
