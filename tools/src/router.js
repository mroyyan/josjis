// Moving around the panel without loading it again. A click on a link to
// another page of the panel fetches that page, keeps the header (and the
// scripts that belong to it) as it is, swaps what is under the header, and
// runs the new page's own script. Anything that goes wrong falls back to an
// ordinary page load, so a link never stops working.
(function () {
  'use strict';
  if (window.JJRouter || !window.fetch || !window.DOMParser || !window.history || !history.pushState) { return; }

  var PERSIST = { 'router.js': 1, 'avatar.js': 1, 'util.js': 1, 'sidebar.js': 1 };
  var PAGE = /^\/(?:|sites|sites\/[^/]+|sites\/[^/]+\/(?:env|deployments|protect|files|wordpress|tasks|access|performance|activity|processes|sftp)|databases|docker|security|security\/(?:hardening|permissions)|components|backups|logs|settings|tokens|account|updates|notifications|servers|certificates|monitoring|server|uptime)$/;

  // Listeners and timers that a page's script adds are remembered so the next
  // page can remove them: the header stays, but the old page's handlers must go.
  var tracking = false, tracked = [], timers = [];
  var addOrig = EventTarget.prototype.addEventListener;
  EventTarget.prototype.addEventListener = function (type, fn, opts) {
    if (tracking) { tracked.push([this, type, fn, opts]); }
    return addOrig.call(this, type, fn, opts);
  };
  var intervalOrig = window.setInterval;
  window.setInterval = function () {
    var id = intervalOrig.apply(window, arguments);
    if (tracking) { timers.push(id); }
    return id;
  };
  function cleanup() {
    tracked.forEach(function (x) { x[0].removeEventListener(x[1], x[2], x[3]); });
    tracked = [];
    timers.forEach(function (id) { window.clearInterval(id); });
    timers = [];
  }

  var token = 0, bar = null, barTimer = null;
  function showBar(on) {
    clearTimeout(barTimer);
    if (on) {
      barTimer = setTimeout(function () {
        if (!bar) { bar = document.createElement('div'); bar.className = 'jj-bar'; bar.setAttribute('role', 'progressbar'); bar.setAttribute('aria-label', 'Loading'); document.body.appendChild(bar); }
      }, 180);
    } else if (bar) { bar.parentNode && bar.parentNode.removeChild(bar); bar = null; }
  }

  function isPage(u) { return u.origin === location.origin && PAGE.test(u.pathname.replace(/\/+$/, '') || '/') ; }
  function fall(url) { showBar(false); window.location.assign(url); }

  function stylesheetsOf(d) {
    return Array.prototype.map.call(d.querySelectorAll('link[rel="stylesheet"]'), function (l) { return l.getAttribute('href'); });
  }
  function pageSheet(href) { return /^\/static\/ui\//.test(href) && !/\/fonts\.css$/.test(href); }

  function loadScript(src) {
    return new Promise(function (resolve) {
      var s = document.createElement('script');
      s.src = src;
      s.async = false;
      s.onload = s.onerror = function () { resolve(); };
      document.body.appendChild(s);
    });
  }

  function go(url, push) {
    var my = ++token;
    showBar(true);
    return fetch(url, { credentials: 'same-origin', headers: { 'X-Requested-With': 'josjis-nav' } }).then(function (r) {
      if (r.redirected && /\/login(\?|$)/.test(r.url)) { throw new Error('signed out'); }
      var ct = r.headers.get('Content-Type') || '';
      if (!r.ok || ct.indexOf('text/html') < 0) { throw new Error('not a page'); }
      return r.text();
    }).then(function (html) {
      if (my !== token) { return; }
      var doc = new DOMParser().parseFromString(html, 'text/html');
      var root = document.body.firstElementChild, nroot = doc.body.firstElementChild;
      var hdr = root && root.querySelector(':scope > header'), nhdr = nroot && nroot.querySelector(':scope > header');
      if (!hdr || !nhdr) { throw new Error('no header'); }
      return apply(doc, root, hdr, nroot, nhdr, url, push, my);
    }).catch(function () { if (my === token) { fall(url); } });
  }

  function apply(doc, root, hdr, nroot, nhdr, url, push, my) {
    // 1. The new page's stylesheets load (switched off) before anything changes.
    var have = stylesheetsOf(document), want = stylesheetsOf(doc);
    var added = [];
    want.forEach(function (h) {
      if (have.indexOf(h) >= 0) { return; }
      var l = document.createElement('link');
      l.rel = 'stylesheet'; l.href = h; l.media = 'not all';
      // A page's own stylesheet goes before app.css, as in a normal load: app.css has the last word.
      var appCss = document.head.querySelector('link[rel="stylesheet"][href="/static/app.css"]');
      added.push(new Promise(function (ok) { l.onload = l.onerror = function () { ok(l); }; if (appCss && pageSheet(h)) { document.head.insertBefore(l, appCss); } else { document.head.appendChild(l); } }));
    });
    return Promise.all(added).then(function (links) {
      if (my !== token) { links.forEach(function (l) { l.parentNode && l.parentNode.removeChild(l); }); return; }
      var scripts = Array.prototype.filter.call(doc.querySelectorAll('script[src]'), function (s) {
        var name = s.getAttribute('src').split('/').pop();
        return !PERSIST[name];
      }).map(function (s) { return s.getAttribute('src'); });
      var needUtil = !window.JJ && Array.prototype.some.call(doc.querySelectorAll('script[src]'), function (s) { return /\/util\.js$/.test(s.getAttribute('src')); });

      function swap() {
        cleanup();
        // Everything the old page put on top of the document goes.
        Array.prototype.forEach.call(document.querySelectorAll('body > dialog, body > .jj-bar'), function (e) { e.parentNode.removeChild(e); });
        bar = null;
        links.forEach(function (l) { l.media = 'all'; });
        Array.prototype.forEach.call(document.head.querySelectorAll('link[rel="stylesheet"]'), function (l) {
          var h = l.getAttribute('href');
          if (pageSheet(h) && want.indexOf(h) < 0) { l.parentNode.removeChild(l); }
        });
        // The header stays; the menu shows the new page.
        Array.prototype.forEach.call(hdr.querySelectorAll('nav a'), function (a) {
          var m = nhdr.querySelector('nav a[href="' + a.getAttribute('href') + '"]');
          if (m) { a.className = m.className; }
        });
        hdr.classList.remove('jj-has-avatar-x');
        while (hdr.nextSibling) { root.removeChild(hdr.nextSibling); }
        var node = nhdr.nextSibling;
        while (node) { var next = node.nextSibling; root.appendChild(document.adoptNode(node)); node = next; }
        document.body.className = doc.body.className;
        document.title = doc.title;
        if (push === true) { history.pushState({ jj: 1 }, '', url); }
        window.scrollTo(0, 0);
      }

      return Promise.resolve().then(function () {
        swap();
        // A short fade for what comes in (a view transition would wait for a visible window).
        root.classList.add('jj-enter');
        setTimeout(function () { root.classList.remove('jj-enter'); }, 220);
      }).then(function () {
        var chain = Promise.resolve();
        if (needUtil) { chain = chain.then(function () { tracking = false; return loadScript('/static/util.js'); }); }
        chain = chain.then(function () { tracking = true; });
        scripts.forEach(function (src) { chain = chain.then(function () { return loadScript(src); }); });
        return chain;
      }).then(function () {
        if (window.JJ && window.JJ.enhance) { window.JJ.enhance(); }
        showBar(false);
        var h = document.querySelector('body > div h1, body > div .jj-sitename');
        document.dispatchEvent(new CustomEvent('jj:page', { detail: { url: url } }));
        if (h) { h.setAttribute('tabindex', '-1'); try { h.focus({ preventScroll: true }); } catch (e) { /* ignore */ } }
      });
    });
  }

  document.addEventListener('click', function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) { return; }
    var a = e.target.closest && e.target.closest('a[href]');
    if (!a || (a.target && a.target !== '_self') || a.hasAttribute('download')) { return; }
    var u = new URL(a.href, location.href);
    if (!isPage(u)) { return; }
    e.preventDefault();
    if (u.pathname === location.pathname && u.search === location.search) { return; }
    go(u.pathname + u.search, true);
  });

  window.addEventListener('popstate', function () { go(location.pathname + location.search, false); });

  window.JJRouter = {
    go: function (url) { var u = new URL(url, location.href); if (isPage(u)) { return go(u.pathname + u.search, true); } window.location.assign(url); },
    track: function (on) { tracking = !!on; },
    untracked: function (fn) { var was = tracking; tracking = false; try { return fn(); } finally { tracking = was; } }
  };
  // Page scripts start after this file, avatar.js and util.js have run.
  history.replaceState({ jj: 1 }, '', location.href);
  // The side menu is built once and stays while pages change.
  loadScript('/static/sidebar.js');
})();
