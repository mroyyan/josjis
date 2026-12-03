#!/usr/bin/env node
// Renders the design components in design/source into plain static HTML plus
// one stylesheet. Every inline style="..." becomes a CSS class, so the output
// works under a strict Content-Security-Policy and stays pixel-identical to
// the design.
//
//   node tools/uibuild.mjs            build everything into design/build
//
// No dependencies.

import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const SRC = 'design/source';
const OUT = process.env.JJ_UI_OUT || 'design/build'; // tools/build.mjs builds into a staging folder

const VOID = new Set(['input', 'img', 'br', 'hr', 'meta', 'link', 'source', 'wbr']);

// ---------------------------------------------------------------- parsing

function parseHTML(src) {
  const root = { type: 'el', tag: '#root', attrs: [], children: [] };
  const stack = [root];
  let i = 0;
  const top = () => stack[stack.length - 1];
  while (i < src.length) {
    if (src[i] !== '<') {
      const j = src.indexOf('<', i);
      const end = j === -1 ? src.length : j;
      top().children.push({ type: 'text', text: src.slice(i, end) });
      i = end;
      continue;
    }
    if (src.startsWith('<!--', i)) {
      const j = src.indexOf('-->', i);
      i = j === -1 ? src.length : j + 3;
      continue;
    }
    if (src[i + 1] === '/') {
      const j = src.indexOf('>', i);
      const name = src.slice(i + 2, j).trim().toLowerCase();
      for (let k = stack.length - 1; k > 0; k--) {
        if (stack[k].tag === name) { stack.length = k; break; }
      }
      i = j + 1;
      continue;
    }
    // opening tag
    let j = i + 1;
    while (j < src.length && /[\w:-]/.test(src[j])) j++;
    const tag = src.slice(i + 1, j);
    const attrs = [];
    let selfClose = false;
    for (;;) {
      while (j < src.length && /\s/.test(src[j])) j++;
      if (src[j] === '>') { j++; break; }
      if (src[j] === '/' && src[j + 1] === '>') { selfClose = true; j += 2; break; }
      let k = j;
      while (k < src.length && !/[\s=/>]/.test(src[k])) k++;
      const name = src.slice(j, k);
      j = k;
      while (j < src.length && /\s/.test(src[j])) j++;
      let value = '';
      if (src[j] === '=') {
        j++;
        while (j < src.length && /\s/.test(src[j])) j++;
        if (src[j] === '"' || src[j] === "'") {
          const q = src[j];
          const e = src.indexOf(q, j + 1);
          value = src.slice(j + 1, e);
          j = e + 1;
        } else {
          let e = j;
          while (e < src.length && !/[\s>]/.test(src[e])) e++;
          value = src.slice(j, e);
          j = e;
        }
      }
      if (name) attrs.push([name, value]);
    }
    const node = { type: 'el', tag: tag.toLowerCase(), attrs, children: [], selfClose };
    top().children.push(node);
    if (!selfClose && !VOID.has(node.tag)) stack.push(node);
    i = j;
  }
  return root;
}

// ---------------------------------------------------------------- screens

const cache = new Map();

function loadScreen(name) {
  if (cache.has(name)) return cache.get(name);
  const file = path.join(SRC, name + '.dc.html');
  const src = fs.readFileSync(file, 'utf8');
  const helmet = /<helmet>([\s\S]*?)<\/helmet>/.exec(src);
  const css = helmet ? (/<style>([\s\S]*?)<\/style>/.exec(helmet[1]) || [, ''])[1] : '';
  const script = (/<script type="text\/x-dc"[^>]*>([\s\S]*?)<\/script>/.exec(src) || [, ''])[1];
  const attr = /<script type="text\/x-dc"[^>]*data-props='([^']*)'/.exec(src);
  let meta = {};
  if (attr) {
    meta = JSON.parse(attr[1].replace(/&amp;/g, '&').replace(/&#39;/g, "'"));
  }
  const title = (/<title>([\s\S]*?)<\/title>/.exec(src) || [, name])[1];
  let body = /<x-dc>([\s\S]*?)<\/x-dc>/.exec(src)[1];
  if (helmet) body = body.replace(helmet[0], '');
  const screen = { name, css, script, meta, title, tree: parseHTML(body) };
  cache.set(name, screen);
  return screen;
}

function values(screen, props) {
  const defaults = {};
  for (const [k, v] of Object.entries(screen.meta)) {
    if (k.startsWith('$') || !v || typeof v !== 'object') continue;
    if ('default' in v) defaults[k] = v.default;
  }
  const merged = { ...defaults, ...props };
  const ctx = vm.createContext({
    DCLogic: class { constructor(p) { this.props = p || {}; this.state = {}; } setState() {} },
    console, Object, Math, JSON, Array, String, Number, Date,
  });
  vm.runInContext(screen.script + '\n;globalThis.__C = Component;', ctx);
  const inst = new ctx.__C(merged);
  return inst.renderVals();
}

// ------------------------------------------------------------- evaluation

function evalExpr(expr, scope) {
  expr = expr.trim();
  if (expr === 'true') return true;
  if (expr === 'false') return false;
  if (expr === 'null' || expr === 'undefined') return undefined;
  if (/^-?\d+(\.\d+)?$/.test(expr)) return Number(expr);
  let cur = scope;
  for (const part of expr.split('.')) {
    if (cur == null) return undefined;
    cur = cur[part];
  }
  return cur;
}

const HOLE = /\{\{([^}]*)\}\}/g;
const WHOLE = /^\s*\{\{([^}]*)\}\}\s*$/;

function esc(s) {
  return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

function interpolate(s, scope) {
  return s.replace(HOLE, (_, e) => {
    const v = evalExpr(e, scope);
    return v == null || v === false ? '' : String(v);
  });
}

// ----------------------------------------------------------- style classes

const styleClasses = new Map(); // style text -> class name
const taken = new Map(); // class name -> style text

function fnv(s) {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) { h ^= s.charCodeAt(i); h = Math.imul(h, 0x01000193) >>> 0; }
  return h;
}

function classFor(style) {
  const norm = style.trim().replace(/;+\s*$/, '');
  if (styleClasses.has(norm)) return styleClasses.get(norm);
  let name = 'u' + fnv(norm).toString(36);
  while (taken.has(name) && taken.get(name) !== norm) name += 'x';
  taken.set(name, norm);
  styleClasses.set(norm, name);
  return name;
}

// -------------------------------------------------------------- rendering

const state = { helmet: [] };

function renderChildren(children, scope, page) {
  return children.map((c) => renderNode(c, scope, page)).join('');
}

function renderNode(node, scope, page) {
  if (node.type === 'text') {
    // static text is already HTML; only hole values are escaped
    let out = '';
    let last = 0;
    for (const m of node.text.matchAll(HOLE)) {
      out += node.text.slice(last, m.index);
      const v = evalExpr(m[1], scope);
      out += v == null || v === false ? '' : esc(v);
      last = m.index + m[0].length;
    }
    return out + node.text.slice(last);
  }
  const attr = (n) => (node.attrs.find((a) => a[0] === n) || [])[1];

  switch (node.tag) {
    case 'sc-for': {
      const list = evalExpr(WHOLE.exec(attr('list'))[1], scope) || [];
      const as = attr('as');
      return list.map((item, i) => {
        const s = Object.create(scope);
        s[as] = item;
        s.$index = i;
        return renderChildren(node.children, s, page);
      }).join('');
    }
    case 'sc-if': {
      const m = WHOLE.exec(attr('value') || '');
      const v = m ? evalExpr(m[1], scope) : attr('value');
      return v ? renderChildren(node.children, scope, page) : '';
    }
    case 'dc-import': {
      const props = {};
      for (const [k, v] of node.attrs) {
        if (k === 'name' || k.startsWith('hint-')) continue;
        const camel = k.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        const w = WHOLE.exec(v);
        props[camel] = w ? evalExpr(w[1], scope) : v;
      }
      const child = loadScreen(attr('name'));
      state.helmet.push({ page, css: child.css });
      return renderChildren(child.tree.children, values(child, props), page);
    }
  }

  let attrs = '';
  let cls = '';
  let style = '';
  for (const [k, v] of node.attrs) {
    if (k.startsWith('hint-')) continue;
    const w = WHOLE.exec(v);
    let val;
    if (w) {
      const x = evalExpr(w[1], scope);
      if (x == null || x === false) continue;
      val = x === true ? '' : String(x);
    } else {
      val = interpolate(v, scope);
    }
    if (k === 'style') { style = val; continue; }
    if (k === 'class') { cls = val; continue; }
    if (k === 'href') val = val.replace(/\.dc\.html(#.*)?$/, '.html$1');
    attrs += val === '' && w ? ` ${k}` : ` ${k}="${esc(val).replace(/&amp;amp;/g, '&amp;')}"`;
  }
  if (style.trim()) cls = (cls + ' ' + classFor(style)).trim();
  const open = `<${node.tag}${cls ? ` class="${cls}"` : ''}${attrs}`;
  if (VOID.has(node.tag)) return open + '>';
  if (node.selfClose) return open + '/>';
  return `${open}>${renderChildren(node.children, scope, page)}</${node.tag}>`;
}

// -------------------------------------------------------------- stylesheet

function scopeHelmet(css, page) {
  const scope = `:where(.pg-${page})`;
  return css.split('}').map((rule) => {
    const i = rule.indexOf('{');
    if (i === -1) return '';
    const sels = rule.slice(0, i).split(',').map((s) => s.trim()).filter(Boolean);
    const decl = rule.slice(i + 1);
    const out = sels.map((s) => {
      if (s === 'body') return `.pg-${page}`;
      return `${scope} ${s}`;
    });
    return `${out.join(',')}{${decl}}`;
  }).filter(Boolean).join('\n');
}

// ------------------------------------------------------------------- build

function build() {
  fs.rmSync(OUT, { recursive: true, force: true });
  fs.mkdirSync(OUT, { recursive: true });

  const names = fs.readdirSync(SRC).filter((f) => f.endsWith('.dc.html')).map((f) => f.replace('.dc.html', '')).sort();
  const screens = [];
  const pages = {};

  for (const name of names) {
    const screen = loadScreen(name);
    state.helmet = [{ page: name, css: screen.css }];
    const html = renderChildren(screen.tree.children, values(screen, {}), name);
    pages[name] = { html, helmet: state.helmet.slice(), screen };
    const size = screen.meta.$preview || { width: 1440, height: 900 };
    screens.push({ name, title: screen.title, width: size.width, height: size.height });
  }

  const helmetCss = [];
  for (const p of Object.values(pages)) {
    for (const h of p.helmet) helmetCss.push(scopeHelmet(h.css, p.screen.name));
  }
  const utilCss = [...taken.entries()].map(([n, s]) => `.${n}{${s}}`).join('\n');
  fs.writeFileSync(path.join(OUT, 'ui.css'), helmetCss.join('\n') + '\n' + utilCss + '\n');

  for (const [name, p] of Object.entries(pages)) {
    const doc = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${esc(p.screen.title)}</title>
<link rel="stylesheet" href="fonts.css">
<link rel="stylesheet" href="ui.css">
</head>
<body class="pg-${name}">
${p.html}
</body>
</html>
`;
    fs.writeFileSync(path.join(OUT, name + '.html'), doc);
  }

  fs.writeFileSync(path.join(OUT, 'screens.json'), JSON.stringify(screens, null, 2));
  fs.writeFileSync(path.join(OUT, 'index.html'), indexPage(screens));
  console.log(`built ${screens.length} screens, ${taken.size} style classes`);
}

function indexPage(screens) {
  const row = (s) => `<li><a href="${s.name}.html">${esc(s.title)}</a> <span>${s.width}x${s.height}</span></li>`;
  const light = screens.filter((s) => !s.name.endsWith('Dark'));
  const dark = screens.filter((s) => s.name.endsWith('Dark'));
  return `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>JosJis screens</title>
<link rel="stylesheet" href="index.css"></head>
<body><main><h1>JosJis screens</h1>
<section><h2>Light</h2><ul>${light.map(row).join('')}</ul></section>
<section><h2>Dark</h2><ul>${dark.map(row).join('')}</ul></section>
</main></body></html>
`;
}

build();
fs.writeFileSync(path.join(OUT, 'index.css'), `body{font-family:system-ui,sans-serif;margin:32px;background:#f1efe8;color:#111}
main{max-width:900px;margin:auto}ul{columns:2;padding-left:18px}li{margin:6px 0}span{color:#666;font-size:12px}a{color:#111}
`);
