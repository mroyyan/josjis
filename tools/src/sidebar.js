// The side menu. It is built from this fixed list, outside the page the router
// swaps, so it stays while pages change; the old menu in the header is hidden
// by CSS once this runs. On a narrow screen it is a drawer; on a wide one it
// can be folded away. Nothing here is typed by a user or read from a page.
(function () {
  'use strict';
  if (window.JJSidebar || !document.body || !document.querySelector('body > div > header')) { return; }
  window.JJSidebar = true;

  var GROUPS = [
    { title: 'Main', items: [['Dashboard', '/'], ['Sites', '/sites'], ['Databases', '/databases'], ['Docker', '/docker']] },
    { title: 'Operations', items: [['Backups', '/backups'], ['Logs', '/logs'], ['Components', '/components'], ['Uptime', '/uptime'], ['Monitoring', '/monitoring']] },
    { title: 'Security', items: [['Security', '/security'], ['Certificates', '/certificates'], ['Tokens', '/tokens']] },
    { title: 'Server', items: [['Server', '/server'], ['Notifications', '/notifications'], ['Servers', '/servers']] },
    { title: '', items: [['Settings', '/settings'], ['Account', '/account']] }
  ];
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
  var links = [];
  GROUPS.forEach(function (g) {
    var sec = el('div', 'jj-side-group');
    if (g.title) { sec.appendChild(el('div', 'jj-side-title', g.title)); }
    g.items.forEach(function (it) {
      var a = el('a', 'jj-side-link', it[0]);
      a.href = it[1];
      links.push(a);
      sec.appendChild(a);
    });
    aside.appendChild(sec);
  });
  var shade = el('div', 'jj-side-shade');
  document.body.appendChild(aside);
  document.body.appendChild(shade);

  var btn = el('button', 'jj-side-btn');
  btn.type = 'button';
  btn.id = 'jj-side-btn';
  btn.setAttribute('aria-controls', 'jj-side');
  btn.setAttribute('aria-label', 'Menu');
  btn.appendChild(el('span', 'jj-side-bars'));
  var hdr = document.querySelector('body > div > header');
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
