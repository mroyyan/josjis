// The side menu: the whole menu, in a column at the left edge with the brand on top. The header
// above the page keeps only the actions (server, notifications, account). It is built from this
// fixed list, outside the page the router swaps, so it stays while pages change. Wide screens fold
// it to a rail of icons; narrow ones show it as a drawer. Nothing here is typed by a user.
(function () {
  'use strict';
  if (window.JJSidebar || !document.body || !document.querySelector('body > div > header')) { return; }
  window.JJSidebar = true;

  var GROUPS = [
    { title: 'Platform', items: [['Dashboard', '/'], ['Sites', '/sites'], ['Databases', '/databases'], ['Docker', '/docker']] },
    { title: 'Manage', items: [['Components', '/components'], ['Backups', '/backups'], ['Logs', '/logs']] },
    { title: 'Observe', items: [['Uptime', '/uptime'], ['Monitoring', '/monitoring']] },
    { title: 'Security', items: [['Security', '/security'], ['Certificates', '/certificates']] },
    { title: 'Admin', items: [['System', '/server'], ['Remote servers', '/servers'], ['Settings', '/settings']] }
  ];
  var ICONS = {
    '/': '<rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/>',
    '/sites': '<circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18"/>',
    '/databases': '<ellipse cx="12" cy="5" rx="8" ry="3"/><path d="M4 5v14c0 1.7 3.6 3 8 3s8-1.3 8-3V5"/><path d="M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3"/>',
    '/docker': '<path d="M21 8l-9-5-9 5v8l9 5 9-5z"/><path d="M3 8l9 5 9-5"/><path d="M12 13v8"/>',
    '/backups': '<rect x="3" y="4" width="18" height="4" rx="1"/><path d="M5 8v11a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V8"/><path d="M10 12h4"/>',
    '/logs': '<path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/><path d="M9 13h6"/><path d="M9 17h6"/>',
    '/components': '<path d="M12 3l9 5-9 5-9-5z"/><path d="M3 13l9 5 9-5"/>',
    '/uptime': '<path d="M3 12h4l3-8 4 16 3-8h4"/>',
    '/monitoring': '<path d="M4 20V10"/><path d="M10 20V4"/><path d="M16 20v-8"/><path d="M22 20H2"/>',
    '/security': '<path d="M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z"/>',
    '/certificates': '<circle cx="12" cy="9" r="6"/><path d="M8.5 14L7 21l5-3 5 3-1.5-7"/>',
    '/tokens': '<circle cx="8" cy="15" r="4"/><path d="M10.8 12.2L20 3"/><path d="M16 7l3 3"/>',
    '/server': '<rect x="3" y="3" width="18" height="7" rx="2"/><rect x="3" y="14" width="18" height="7" rx="2"/><path d="M7 6.5h.01"/><path d="M7 17.5h.01"/>',
    '/notifications': '<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10 21a2 2 0 0 0 4 0"/>',
    '/servers': '<rect x="9" y="3" width="6" height="6" rx="1"/><rect x="3" y="15" width="6" height="6" rx="1"/><rect x="15" y="15" width="6" height="6" rx="1"/><path d="M12 9v3"/><path d="M6 15v-3h12v3"/>',
    '/settings': '<path d="M4 6h10"/><path d="M18 6h2"/><path d="M4 12h2"/><path d="M10 12h10"/><path d="M4 18h8"/><path d="M16 18h4"/><circle cx="16" cy="6" r="2"/><circle cx="8" cy="12" r="2"/><circle cx="14" cy="18" r="2"/>',
    '/panel': '<rect x="3" y="4" width="18" height="16" rx="4"/><path d="M9.5 4v16"/>',
    '/account': '<circle cx="12" cy="8" r="4"/><path d="M4 21c0-4 4-6 8-6s8 2 8 6"/>'
  };
  function icon(path) {
    var ns = 'http://www.w3.org/2000/svg';
    var s = document.createElementNS(ns, 'svg');
    s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('width', '18'); s.setAttribute('height', '18');
    s.setAttribute('fill', 'none'); s.setAttribute('stroke', 'currentColor'); s.setAttribute('stroke-width', '1.8');
    s.setAttribute('stroke-linecap', 'round'); s.setAttribute('stroke-linejoin', 'round'); s.setAttribute('aria-hidden', 'true');
    s.setAttribute('class', 'jj-side-ico');
    // The shapes are constants from the table above, parsed as SVG.
    var d = new DOMParser().parseFromString('<svg xmlns="' + ns + '">' + (ICONS[path] || '') + '</svg>', 'image/svg+xml').documentElement;
    Array.prototype.slice.call(d.childNodes).forEach(function (n) { s.appendChild(document.importNode(n, true)); });
    return s;
  }
  function icon(path) {
    var ns = 'http://www.w3.org/2000/svg';
    var s = document.createElementNS(ns, 'svg');
    s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('width', '19'); s.setAttribute('height', '19');
    s.setAttribute('fill', 'none'); s.setAttribute('stroke', 'currentColor'); s.setAttribute('stroke-width', '1.8');
    s.setAttribute('stroke-linecap', 'round'); s.setAttribute('stroke-linejoin', 'round'); s.setAttribute('aria-hidden', 'true');
    s.setAttribute('class', 'jj-side-ico');
    // The shapes are constants from the table above, parsed as SVG.
    var d = new DOMParser().parseFromString('<svg xmlns="' + ns + '">' + (ICONS[path] || '') + '</svg>', 'image/svg+xml').documentElement;
    Array.prototype.slice.call(d.childNodes).forEach(function (n) { s.appendChild(document.importNode(n, true)); });
    return s;
  }
  var KEY = 'jj.side';
  var root = document.documentElement;

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text != null) { e.textContent = text; }
    return e;
  }
  function store(v) { try { if (v == null) { window.localStorage.removeItem(KEY); } else { window.localStorage.setItem(KEY, v); } } catch (e) { /* nothing to keep it in */ } }
  function stored() { try { return window.localStorage.getItem(KEY); } catch (e) { return null; } }
  function narrow() { return window.matchMedia && window.matchMedia('(max-width: 860px)').matches; }

  var aside = el('aside', 'jj-side');
  aside.id = 'jj-side';
  aside.setAttribute('aria-label', 'Menu');
  var brand = el('a', 'jj-side-brand');
  brand.href = '/';
  var logo = document.createElement('img');
  logo.src = '/static/logo.svg'; logo.alt = ''; logo.width = 38; logo.height = 24; logo.className = 'jj-side-logo';
  var bt = el('span', 'jj-side-brandtext');
  bt.appendChild(el('span', 'jj-side-name', 'Josjis'));
  var verEl = el('span', 'jj-side-ver', 'Server panel');
  bt.appendChild(verEl);
  brand.appendChild(logo); brand.appendChild(bt);
  aside.appendChild(brand);
  function syncVer() { var v = document.getElementById('ver'); var m = v && /v\s*\d[\w.\-+]*/i.exec(v.textContent); verEl.textContent = m ? 'Server panel ' + m[0].replace(/\s+/g, '') : 'Server panel'; }
  syncVer();
  var vnode = document.getElementById('ver');
  if (vnode && window.MutationObserver) { new MutationObserver(syncVer).observe(vnode, { childList: true, characterData: true, subtree: true }); }

  var links = [];
  var nav = el('nav', 'jj-side-nav');
  aside.appendChild(nav);
  GROUPS.forEach(function (g) {
    var sec = el('div', 'jj-side-group');
    sec.appendChild(el('div', 'jj-side-title', g.title));
    g.items.forEach(function (it) {
      var a = el('a', 'jj-side-link');
      a.href = it[1];
      a.title = it[0];
      a.appendChild(icon(it[1]));
      a.appendChild(el('span', 'jj-side-label', it[0]));
      links.push(a);
      sec.appendChild(a);
    });
    nav.appendChild(sec);
  });
  var shade = el('div', 'jj-side-shade');
  document.body.appendChild(aside);
  document.body.appendChild(shade);

  var hdr = document.querySelector('body > div > header');
  // The old menu of the header goes: the whole menu is in the side menu.
  var hnav = hdr.querySelector('nav');
  if (hnav && !hnav.hasAttribute('aria-label')) {
    while (hnav.firstChild) { hnav.removeChild(hnav.firstChild); }
    hnav.className += ' jj-hnav';
  }
  // A link to the project on GitHub, in the header, to the right of the menu button's row.
  var GH = 'M12 2C6.48 2 2 6.58 2 12.25c0 4.53 2.87 8.37 6.84 9.73.5.1.68-.22.68-.49 0-.24-.01-.88-.01-1.73-2.78.62-3.37-1.37-3.37-1.37-.45-1.18-1.11-1.5-1.11-1.5-.91-.64.07-.62.07-.62 1 .07 1.53 1.06 1.53 1.06.89 1.57 2.34 1.12 2.91.85.09-.66.35-1.12.63-1.38-2.22-.26-4.56-1.14-4.56-5.07 0-1.12.39-2.04 1.03-2.76-.1-.26-.45-1.3.1-2.72 0 0 .84-.28 2.75 1.05A9.4 9.4 0 0 1 12 6.84c.85 0 1.7.12 2.5.35 1.91-1.33 2.75-1.05 2.75-1.05.55 1.42.2 2.46.1 2.72.64.72 1.03 1.64 1.03 2.76 0 3.94-2.34 4.8-4.57 5.06.36.32.68.94.68 1.9 0 1.37-.01 2.47-.01 2.81 0 .27.18.59.69.49A10.03 10.03 0 0 0 22 12.25C22 6.58 17.52 2 12 2z';
  if (hnav && hnav.parentNode) {
    var gh = el('a', 'jj-hgh');
    gh.href = 'https://github.com/mroyyan/josjis';
    gh.target = '_blank';
    gh.rel = 'noopener noreferrer';
    gh.title = 'Josjis on GitHub';
    gh.setAttribute('aria-label', 'Josjis on GitHub (opens in a new tab)');
    var ns = 'http://www.w3.org/2000/svg';
    var gs = document.createElementNS(ns, 'svg');
    gs.setAttribute('viewBox', '0 0 24 24'); gs.setAttribute('width', '24'); gs.setAttribute('height', '24'); gs.setAttribute('aria-hidden', 'true');
    var gp = document.createElementNS(ns, 'path');
    gp.setAttribute('d', GH); gp.setAttribute('fill', 'currentColor');
    gs.appendChild(gp); gh.appendChild(gs);
    hnav.parentNode.insertBefore(gh, hnav.nextSibling);
  }
  var btn = el('button', 'jj-side-btn');
  btn.type = 'button';
  btn.id = 'jj-side-btn';
  btn.setAttribute('aria-controls', 'jj-side');
  btn.setAttribute('aria-label', 'Menu');
  btn.appendChild(icon('/panel'));
  hdr.insertBefore(btn, hdr.firstChild);

  function state() {
    var open = narrow() ? root.getAttribute('data-jj-drawer') === 'open' : root.getAttribute('data-jj-side') !== 'folded';
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
    return open;
  }
  function mark() {
    var path = location.pathname.replace(/\/+$/, '') || '/';
    var best = null, len = -1;
    links.forEach(function (a) {
      var h = a.getAttribute('href');
      var hit = h === '/' ? path === '/' : (path === h || path.indexOf(h + '/') === 0);
      if (hit && h.length > len) { best = a; len = h.length; }
    });
    links.forEach(function (a) {
      if (a === best) { a.setAttribute('aria-current', 'page'); } else { a.removeAttribute('aria-current'); }
    });
  }
  function closeDrawer() { root.removeAttribute('data-jj-drawer'); state(); }

  root.setAttribute('data-jj-side', stored() === 'folded' ? 'folded' : 'open');
  btn.addEventListener('click', function () {
    if (narrow()) {
      if (root.getAttribute('data-jj-drawer') === 'open') { root.removeAttribute('data-jj-drawer'); } else { root.setAttribute('data-jj-drawer', 'open'); }
    } else if (root.getAttribute('data-jj-side') === 'folded') {
      root.setAttribute('data-jj-side', 'open'); store(null);
    } else {
      root.setAttribute('data-jj-side', 'folded'); store('folded');
    }
    state();
  });
  shade.addEventListener('click', closeDrawer);
  aside.addEventListener('click', function (e) { if (e.target && e.target.closest && e.target.closest('a')) { closeDrawer(); } });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && root.getAttribute('data-jj-drawer') === 'open') { closeDrawer(); btn.focus(); } });
  window.addEventListener('popstate', function () { mark(); closeDrawer(); });
  window.addEventListener('resize', function () { if (!narrow()) { root.removeAttribute('data-jj-drawer'); } state(); });
  // The router changes the address with pushState: look at it after each change.
  var push = history.pushState;
  history.pushState = function () { var r = push.apply(this, arguments); mark(); closeDrawer(); return r; };
  mark();
  state();
})();
