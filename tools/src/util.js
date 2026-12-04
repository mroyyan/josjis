// Shared by the Logs and Settings pages.
window.JJ = (function () {
  'use strict';
  // What this file sets up on the header stays for every page; the router must not undo it.
  if (window.JJRouter) { window.JJRouter.track(false); }
  var csrf = '';

  // Loading and error states shared by every page: a thin bar while a request
  // takes longer than a moment, and a notice when the panel cannot be reached,
  // is busy (429) or fails (5xx). The notice goes away with the next good answer.
  var inflight = 0, barTimer = null, bar = null, note = null;
  function showBar(on) {
    if (on && !bar) {
      bar = document.createElement('div');
      bar.className = 'jj-bar';
      bar.setAttribute('role', 'progressbar');
      bar.setAttribute('aria-label', 'Loading');
      document.body.appendChild(bar);
    } else if (!on && bar) {
      bar.parentNode.removeChild(bar);
      bar = null;
    }
  }
  function begin() {
    inflight++;
    if (!barTimer) { barTimer = setTimeout(function () { barTimer = null; if (inflight > 0) { showBar(true); } }, 400); }
  }
  function end() {
    inflight = Math.max(0, inflight - 1);
    if (inflight === 0) { clearTimeout(barTimer); barTimer = null; showBar(false); }
  }
  function notice(text) {
    if (!text) { if (note) { note.parentNode.removeChild(note); note = null; } return; }
    if (!note) {
      note = document.createElement('div');
      note.className = 'jj-note';
      note.setAttribute('role', 'alert');
      document.body.appendChild(note);
    }
    note.textContent = text;
  }
  function judge(status) {
    if (status >= 500) { notice('The panel answered with an error (' + status + '). Try again in a moment.'); }
    else if (status === 429) { notice('Too many requests. Wait a few seconds.'); }
    else { notice(''); }
  }
  function unreachable() { notice('Cannot reach the panel. Check your connection or that it is running; this page will keep trying when you act.'); }

  function get(path) {
    begin();
    return fetch(path, { credentials: 'same-origin' }).then(function (r) {
      end();
      judge(r.status);
      if (r.status === 401) { window.location.replace('/login'); return null; }
      if (r.status === 403) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          if (j.code === 'must_change_password' && window.location.pathname !== '/account') { window.location.replace('/account'); }
          return { error: 403 };
        });
      }
      return r.ok ? r.json() : { error: r.status };
    }, function () { end(); unreachable(); return { error: 'network' }; });
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }

  function when(ts) {
    var d = new Date(ts * 1000), now = new Date();
    var hm = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    if (d.toDateString() === now.toDateString()) { return 'Today, ' + hm; }
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' });
  }

  var meP = get('/api/v1/me');
  var ready = meP.then(function (j) {
    if (j && j.csrf) { csrf = j.csrf; }
  });





  // ---- Pages for long lists ----------------------------------------------------
  // Shows as many rows as fit under the list without scrolling the page (at
  // least 5), with page buttons below. box holds the rows; draw(item, index)
  // returns one row.
  function paginate(box, items, draw, opts) {
    opts = opts || {};
    var pager = box._jjPager;
    if (!pager) {
      pager = document.createElement('nav');
      pager.className = 'jj-pager';
      pager.setAttribute('aria-label', 'Pages');
      box.parentNode.insertBefore(pager, box.nextSibling);
      box._jjPager = pager;
    }
    var first = box._jjFirst || 0;
    function sizeNow() {
      if (opts.size) { return opts.size; }
      var rowH = opts.rowHeight || 52;
      var top = box.getBoundingClientRect().top + window.scrollY;
      return Math.max(5, Math.min(50, Math.floor((window.innerHeight - top - 120) / rowH)));
    }
    function draw1() {
      var size = sizeNow();
      if (first >= items.length) { first = Math.max(0, items.length - size); }
      first = Math.floor(first / size) * size;
      box._jjFirst = first;
      box.textContent = '';
      items.slice(first, first + size).forEach(function (it, i) { box.appendChild(draw(it, first + i)); });
      pager.textContent = '';
      var pages = Math.ceil(items.length / size), cur = Math.floor(first / size);
      pager.hidden = pages <= 1;
      if (pages <= 1) { return; }
      var info = el('span', 'jj-pager-info', (first + 1) + '–' + Math.min(first + size, items.length) + ' of ' + items.length);
      var btns = el('span', 'jj-pager-btns');
      function pb(label, page, cls, disabled, aria) {
        var b = el('button', 'jj-pg ' + (cls || ''), label);
        b.type = 'button';
        b.disabled = !!disabled;
        if (aria) { b.setAttribute('aria-label', aria); }
        if (cls && cls.indexOf('on') >= 0) { b.setAttribute('aria-current', 'page'); }
        b.addEventListener('click', function () { first = page * size; draw1(); });
        btns.appendChild(b);
      }
      pb('‹', cur - 1, '', cur === 0, 'Previous page');
      var shown = [], p;
      for (p = 0; p < pages; p++) { if (p === 0 || p === pages - 1 || Math.abs(p - cur) <= 1) { shown.push(p); } }
      var prev = -1;
      shown.forEach(function (n) {
        if (prev >= 0 && n - prev > 1) { btns.appendChild(el('span', 'jj-pg-gap', '…')); }
        pb(String(n + 1), n, n === cur ? 'on' : '', false, 'Page ' + (n + 1));
        prev = n;
      });
      pb('›', cur + 1, '', cur >= pages - 1, 'Next page');
      pager.appendChild(info); pager.appendChild(btns);
    }
    draw1();
    // A taller or shorter window changes how many rows fit.
    if (!box._jjResize) {
      var t = null;
      box._jjResize = function () { clearTimeout(t); t = setTimeout(function () { if (box.isConnected) { draw1(); } }, 150); };
      window.addEventListener('resize', box._jjResize);
    }
    box._jjRedraw = draw1;
  }


  // ---- A small menu under a button, and a short confirmation message ---------------
  var openMenuEl = null;
  function closeMenu() { if (openMenuEl && openMenuEl.parentNode) { openMenuEl.parentNode.removeChild(openMenuEl); } openMenuEl = null; }
  document.addEventListener('click', function (e) { if (openMenuEl && !openMenuEl.contains(e.target) && !(e.target.closest && e.target.closest('.fm-morebtn'))) { closeMenu(); } });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape') { closeMenu(); } });
  // anchor is the element the menu hangs from (it must be position: relative);
  // items are { label, run, danger } or null for a divider.
  function menu(anchor, items) {
    closeMenu();
    var m = el('div', 'fm-menu');
    m.setAttribute('role', 'menu');
    items.forEach(function (it) {
      if (!it) { m.appendChild(el('div', 'fm-menu-sep')); return; }
      var b = el('button', 'fm-menu-item' + (it.danger ? ' danger' : ''), it.label);
      b.type = 'button';
      b.setAttribute('role', 'menuitem');
      b.addEventListener('click', function () { closeMenu(); it.run(); });
      m.appendChild(b);
    });
    anchor.appendChild(m);
    openMenuEl = m;
    var r = m.getBoundingClientRect();
    if (r.bottom > window.innerHeight - 8 && anchor.getBoundingClientRect().top > r.height + 16) { m.classList.add('up'); }
    var first = m.querySelector('button');
    if (first) { first.focus(); }
  }
  function isMenuOpenIn(anchor) { return !!(openMenuEl && openMenuEl.parentNode === anchor); }

  var toastEl = null, toastTimer = null;
  function toast(text, bad) {
    if (!toastEl) { toastEl = el('div', 'jj-toast'); toastEl.setAttribute('role', 'status'); document.body.appendChild(toastEl); }
    toastEl.textContent = text;
    toastEl.className = 'jj-toast on' + (bad ? ' bad' : '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { toastEl.classList.remove('on'); }, bad ? 6000 : 3500);
  }

  // ---- The one way to ask for a second factor ---------------------------------
  // A dialog like the sign-in one: six boxes for the code. confirm2FA() asks
  // only when the session's last confirmation is too old, and withCode() runs
  // an action and, if the panel says a code is needed, asks and runs it again.
  // Go to another page of the panel without loading it again when the router is there.
  function go(url) { if (window.JJRouter) { window.JJRouter.go(url); } else { window.location.assign(url); } }

  function askCode(opts) {
    opts = opts || {};
    return new Promise(function (resolve) {
      var dlg = document.createElement('dialog');
      dlg.className = 'jj-dialog jj-code';
      dlg.setAttribute('aria-labelledby', 'jj-ac-title');
      var form = document.createElement('form');
      form.noValidate = true;
      // The same dialog as the sign-in page's second step.
      var title = el('h2', 'd jj-dtitle');
      title.id = 'jj-ac-title';
      title.appendChild(document.createTextNode('Two-step '));
      title.appendChild(el('span', 'ucad0bd', 'check.'));
      var text = el('p', 'jj-dtext', opts.text || 'Enter the current code from your authenticator app. It also covers the next five minutes.');
      var group = el('div', 'u1nbmbbb');
      group.appendChild(el('div', 'l', 'Authenticator code'));
      var wrap = el('div', 'umm2ujz');
      var boxes = [];
      for (var i = 0; i < 6; i++) {
        var b = document.createElement('input');
        b.className = 'd u12v1gap code-box';
        b.inputMode = 'numeric'; b.pattern = '[0-9]*';
        b.autocomplete = i === 0 ? 'one-time-code' : 'off';
        b.setAttribute('aria-label', 'Digit ' + (i + 1));
        boxes.push(b); wrap.appendChild(b);
      }
      group.appendChild(wrap);
      var msgEl = el('div', 'jj-dmsg');
      msgEl.setAttribute('role', 'alert');
      var ok = el('button', 'u1orljfw jj-dgo');
      ok.type = 'submit';
      ok.appendChild(document.createTextNode(opts.ok || 'Confirm'));
      var arrow = el('span', 'u2mdajo');
      arrow.innerHTML = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="#CFFF4A" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12h14M13 6l6 6-6 6"/></svg>';
      ok.appendChild(arrow);
      var cancel = el('button', 'jj-dclose');
      cancel.type = 'button';
      cancel.setAttribute('aria-label', 'Close');
      cancel.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
      form.appendChild(title); form.appendChild(text); form.appendChild(group);
      form.appendChild(msgEl); form.appendChild(ok);
      dlg.appendChild(cancel);
      dlg.appendChild(form);

      function fill(i, digits) {
        for (var k = 0; k < digits.length && i + k < boxes.length; k++) { boxes[i + k].value = digits.charAt(k); boxes[i + k].classList.add('filled'); }
        var n = Math.min(i + digits.length, boxes.length - 1);
        boxes[n].focus();
      }
      boxes.forEach(function (b, i) {
        b.addEventListener('input', function () {
          var d = b.value.replace(/\D/g, '');
          b.value = '';
          if (d) { fill(i, d); }
        });
        b.addEventListener('keydown', function (e) {
          if (e.key === 'Backspace' && !b.value && boxes[i - 1]) { boxes[i - 1].value = ''; boxes[i - 1].classList.remove('filled'); boxes[i - 1].focus(); }
        });
        b.addEventListener('paste', function (e) {
          var t = ((e.clipboardData || {}).getData('text') || '').replace(/\D/g, '').slice(0, 6);
          if (!t) { return; }
          e.preventDefault();
          boxes.forEach(function (x) { x.value = ''; x.classList.remove('filled'); });
          fill(0, t);
        });
      });
      var done = false;
      function finish(v) { if (done) { return; } done = true; dlg.close(); resolve(v); }
      cancel.addEventListener('click', function () { finish(null); });
      dlg.addEventListener('cancel', function (e) { e.preventDefault(); finish(null); });
      form.addEventListener('submit', function (e) {
        e.preventDefault();
        var c = boxes.map(function (x) { return x.value; }).join('');
        if (c.length !== 6) { msgEl.textContent = 'Enter all six digits.'; return; }
        finish(c);
      });
      dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } if (!done) { done = true; resolve(null); } });
      document.body.appendChild(dlg);
      dlg.showModal();
      boxes[0].focus();
    });
  }

  var BAD_CODE = 'That code was not accepted. A code that was just used cannot be used again: wait for the next one.';

  // Resolves when the session has a fresh confirmation: at once if it still has
  // one, otherwise after the person enters a code. Rejects when they cancel or
  // the code is wrong.
  function confirm2FA(opts) {
    return get('/api/v1/me').then(function (me) {
      if (me && me.reauth_left > 0) { return true; }
      return askCode(opts).then(function (code) {
        if (!code) { throw new Error('Cancelled.'); }
        return post('/api/v1/auth/reauth', { code: code }).then(function (r) {
          if (r.status !== 200) { throw new Error(BAD_CODE); }
          return true;
        });
      });
    });
  }

  // fn returns a promise of {status, data}. If the panel wants a code, ask for it and run fn again.
  function withCode(fn, opts) {
    return fn().then(function (r) {
      if (r && r.status === 403 && r.data && r.data.code === 'reauth_required') {
        return confirm2FA(opts).then(fn);
      }
      return r;
    });
  }

  function post(path, body) {
    begin();
    return ready.then(function () {
      return fetch(path, {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' },
        body: JSON.stringify(body || {})
      });
    }).then(function (r) {
      end();
      judge(r.status);
      if (r.status === 401) { window.location.replace('/login'); }
      return r.json().catch(function () { return {}; }).then(function (j) { return { status: r.status, data: j }; });
    }, function () { end(); unreachable(); return { status: 0, data: { error: 'The panel could not be reached.' } }; });
  }
  get('/api/v1/settings').then(function (j) {
    var v = document.getElementById('ver');
    if (j && j.version && v) { v.textContent = 'Server Panel \u00b7 v' + j.version; if (window.JJHdr) { window.JJHdr.save({ ver: v.textContent }); } }
  });
  meP.then(function (me) {
    // Team access: a user limited to some sites sees only the Websites menu
    // and never asks for server-wide facts (the panel would refuse them).
    if (me && me.sites) {
      document.documentElement.classList.add('jj-limited');
      Array.prototype.forEach.call(document.querySelectorAll('header nav a'), function (a) {
        var h = a.getAttribute('href') || '';
        if (h !== '/sites' && h.indexOf('/sites/') !== 0) { a.hidden = true; }
      });
      return;
    }
    get('/api/v1/system').then(function (j) {
      var h = document.getElementById('host');
      if (j && j.hostname && h) { h.textContent = j.hostname; if (window.JJHdr) { window.JJHdr.save({ host: j.hostname }); } }
    });
  });
  function enhance() {
    // The menu marks the page you are on, whatever the page's design said, and a
    // tab group with only one tab to show is left out.
    (function () {
      var links = document.querySelectorAll('header nav a');
      var path = window.location.pathname, best = null;
      Array.prototype.forEach.call(links, function (a) {
        var h = a.getAttribute('href') || '';
        var hit = h === '/' ? path === '/' : (path === h || path.indexOf(h + '/') === 0);
        if (hit && (!best || h.length > best.getAttribute('href').length)) { best = a; }
      });
      // Settings' pages (tokens, account, updates, notifications) belong to Settings.
      if (!best && /^\/(tokens|account|updates|notifications)/.test(path)) {
        best = document.querySelector('header nav a[href="/settings"]');
      }
      Array.prototype.forEach.call(links, function (a) {
        if (a === best) { a.className = 'uet4i4'; a.setAttribute('aria-current', 'page'); }
        else if (a.className.indexOf('uet4i4') >= 0) { a.className = 'u1mii5ma'; a.removeAttribute('aria-current'); }
      });
      Array.prototype.forEach.call(document.querySelectorAll('.uq77zq7, .uurj05q'), function (g) {
        var shown = Array.prototype.filter.call(g.children, function (c) { return c.textContent.trim() !== ''; });
        if (shown.length <= 1) { g.hidden = true; }
      });
    })();

    // Pages used to carry their own authenticator-code field. The code is asked
    // for in one shared dialog now, so those fields (and their notes) go.
    Array.prototype.forEach.call(document.querySelectorAll('input[placeholder*="uthenticator"], input[aria-label*="uthenticator"], #reauth'), function (i) {
      if (i.closest('dialog')) { return; }
      i.required = false;
      var p = i.parentElement;
      i.hidden = true;
      if (p && p.children.length === 1 && p.tagName === 'DIV' && !p.id) { p.hidden = true; }
      if (i.id === 'reauth') { i.hidden = true; }
    });
  }
  enhance();

  var hostBtn = document.getElementById('host');
  if (hostBtn && hostBtn.parentNode && hostBtn.parentNode.tagName === 'BUTTON') {
    hostBtn.parentNode.removeAttribute('tabindex'); // the header's script opens the server menu
  }
  var out = document.getElementById('logout');
  if (out) {
    out.addEventListener('click', function () {
      fetch('/api/v1/auth/logout', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
      }).then(function () { if (window.JJHdr) { window.JJHdr.forget(); } window.location.replace('/login'); });
    });
  }

  // A select field that opens a popover instead of growing the page. Works for
  // one choice or several. opts: { options: [{value,label}], multiple, value,
  // placeholder, label }.
  function select(host, opts) {
    var multiple = !!opts.multiple;
    var details = document.createElement('details');
    details.className = 'msel';
    var summary = document.createElement('summary');
    summary.className = 'field msel-label';
    var pop = document.createElement('div');
    pop.className = 'msel-pop';
    pop.setAttribute('role', 'group');
    pop.setAttribute('aria-label', opts.label || 'Options');
    var name = 'psel-' + Math.random().toString(36).slice(2);
    var inputs = opts.options.map(function (o) {
      var l = document.createElement('label');
      var i = document.createElement('input');
      i.type = multiple ? 'checkbox' : 'radio';
      i.name = name; i.value = o.value;
      if (multiple ? (opts.values || []).indexOf(o.value) >= 0 : o.value === opts.value) { i.checked = true; }
      i.addEventListener('change', function () { refresh(); if (!multiple) { details.open = false; } });
      l.appendChild(i);
      l.appendChild(document.createTextNode(o.label));
      pop.appendChild(l);
      return i;
    });
    function values() { return inputs.filter(function (i) { return i.checked; }).map(function (i) { return i.value; }); }
    function labelOf(v) { return opts.options.filter(function (o) { return o.value === v; })[0].label; }
    function refresh() {
      var v = values();
      summary.textContent = !v.length ? (opts.placeholder || 'Select') : v.length <= 2 ? v.map(labelOf).join(', ') : v.length + ' selected';
    }
    details.appendChild(summary);
    details.appendChild(pop);
    host.appendChild(details);
    // The list is placed against the screen, not inside whatever holds the field, so a
    // dialog that scrolls never cuts it off. It opens upward when there is no room below.
    function place() {
      var r = summary.getBoundingClientRect();
      var below = window.innerHeight - r.bottom - 14, above = r.top - 14;
      pop.style.setProperty('position', 'fixed');
      pop.style.setProperty('right', 'auto');
      pop.style.setProperty('left', Math.round(r.left) + 'px');
      pop.style.setProperty('width', Math.round(r.width) + 'px');
      pop.style.setProperty('max-height', 'none');
      var want = pop.scrollHeight + 4;
      var up = want > below && above > below;
      var room = Math.max(120, up ? above : below);
      pop.style.setProperty('max-height', Math.min(want, room) + 'px');
      pop.style.setProperty('overflow-y', 'auto');
      var h = Math.min(want, room);
      pop.style.setProperty('top', Math.round(up ? r.top - h - 6 : r.bottom + 6) + 'px');
    }
    function closeOnScroll(e) { if (details.open && e.target !== pop && !pop.contains(e.target)) { details.open = false; } }
    details.addEventListener('toggle', function () {
      if (details.open) {
        place();
        window.addEventListener('scroll', closeOnScroll, true);
        window.addEventListener('resize', place);
      } else {
        window.removeEventListener('scroll', closeOnScroll, true);
        window.removeEventListener('resize', place);
      }
    });
    document.addEventListener('click', function (e) { if (!details.contains(e.target)) { details.open = false; } });
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && details.open) { details.open = false; summary.focus(); } });
    refresh();
    return {
      values: values,
      value: function () { return values()[0] || ''; },
      reset: function () { inputs.forEach(function (i) { i.checked = !multiple && i.value === opts.value; }); refresh(); }
    };
  }

  if (window.JJRouter) { window.JJRouter.track(true); }
  // A card with a title and, at the right, a short hint.
  function card(title, hint) {
    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', title));
    if (hint) { h.appendChild(el('span', 'jj-card-hint', hint)); }
    c.appendChild(h);
    return c;
  }
  // Copies text and says so on the button.
  function copy(text, btn) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () { var o = btn.textContent; btn.textContent = 'Copied'; setTimeout(function () { btn.textContent = o; }, 1500); }, function () {});
    }
  }
  // A dialog that shows something once and lets it be copied (a token, a password, codes).
  function reveal(title, text, lines) {
    return modal(title, function (body) {
      body.appendChild(el('p', 'jj-dtext', text));
      var pre = el('pre', 'jj-logbox jj-revealbox', lines);
      body.appendChild(pre);
      var b = el('button', 'fm-btn fm-primary jj-addgo', 'Copy');
      b.type = 'button';
      b.addEventListener('click', function () { copy(lines, b); });
      body.appendChild(b);
    });
  }

  // A coloured tile of the kind the Logs page has: a small label, a big figure, a line of text.
  function tile(color, label, value, sub) {
    var t = el('section', 'jj-tile jj-t-' + color);
    t.appendChild(el('div', 'jj-tl', label));
    if (value !== undefined && value !== null) { t.appendChild(el('div', 'd jj-tn', String(value))); }
    if (sub) { t.appendChild(el('div', 'jj-ts', sub)); }
    return t;
  }

  // A row of coloured tiles for the top of a page. defs: [{ key, color, label, value, sub }];
  // row.set(key, value, sub, color) changes one tile when the data arrives.
  function tiles(defs) {
    var g = el('div', 'jj-tiles4 jj-tilesm');
    var refs = {};
    defs.forEach(function (d) {
      var t = tile(d.color, d.label, d.value == null ? '–' : d.value, d.sub || '');
      refs[d.key] = t; g.appendChild(t);
      var n0 = t.querySelector('.jj-tn'); if (n0 && n0.textContent.length > 8) { n0.classList.add('jj-tnsmall'); }
    });
    g.set = function (key, value, sub, color) {
      var t = refs[key]; if (!t) { return; }
      var n = t.querySelector('.jj-tn'); if (n) { n.textContent = String(value); n.classList.toggle('jj-tnsmall', n.textContent.length > 8); }
      var s = t.querySelector('.jj-ts'); if (s && sub != null) { s.textContent = sub; }
      if (color) { t.className = 'jj-tile jj-t-' + color; }
    };
    return g;
  }

  // Copies text without a browser dialog: the clipboard API, or a hidden text field when it is not allowed.
  function copyText(text) {
    function legacy() {
      var ta = document.createElement('textarea');
      ta.value = text; ta.setAttribute('readonly', ''); ta.style.position = 'fixed'; ta.style.opacity = '0'; ta.style.pointerEvents = 'none';
      document.body.appendChild(ta); ta.select();
      var ok = false;
      try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
      document.body.removeChild(ta);
      return ok;
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text).then(function () { return true; }, function () { return legacy(); });
    }
    return Promise.resolve(legacy());
  }

  // An empty list: a centred message with what to do next. action: { label, href } or { label, onClick }.
  function emptyState(title, text, action) {
    var w = el('div', 'jj-dempty');
    w.appendChild(el('strong', '', title));
    if (text) { w.appendChild(el('span', 'jj-dsub', text)); }
    if (action) {
      var b = el(action.href ? 'a' : 'button', 'fm-btn fm-primary', action.label);
      if (action.href) { b.href = action.href; } else { b.type = 'button'; b.addEventListener('click', action.onClick); }
      w.appendChild(b);
    }
    return w;
  }

  // The card of a list stops filling the screen, and its column headings go, while the list is empty.
  function listState(box, empty) {
    var card = box.closest ? box.closest('section') : null;
    if (card) { card.classList.toggle('jj-isempty', !!empty); }
    var head = box.previousElementSibling;
    if (head) { head.hidden = !!empty; }
    if (box._jjPager) { box._jjPager.hidden = !!empty; }
  }

  // A confirmation like the others. o: { title, text, details: [lines], confirm: 'Delete', cancel: 'Cancel',
  // danger: bool, type: 'text the person must type first', check: 'label of a box, unticked at first' }.
  // Resolves true when confirmed, false when not; with check, it resolves { checked: bool } when confirmed.
  function ask(o) {
    return new Promise(function (resolve) {
      var done = false;
      var dlg = document.createElement('dialog');
      dlg.className = 'jj-dialog jj-ask jj-confirm' + (o.danger ? ' jj-confirm-danger' : '');
      dlg.appendChild(el('h2', 'd jj-dtitle', o.title || 'Are you sure?'));
      if (o.text) { dlg.appendChild(el('p', 'jj-dtext', o.text)); }
      if (o.details && o.details.length) {
        var ul = el('ul', 'jj-confirm-list');
        o.details.forEach(function (d) { ul.appendChild(el('li', '', d)); });
        dlg.appendChild(ul);
      }
      var box = null;
      if (o.check) {
        var cl = el('label', 'jj-wpcheck jj-ask-check');
        box = document.createElement('input'); box.type = 'checkbox'; box.checked = false;
        cl.appendChild(box); cl.appendChild(el('span', '', o.check));
        dlg.appendChild(cl);
      }
      var input = null;
      if (o.type) {
        var lab = el('label', 'jj-confirm-type');
        lab.appendChild(document.createTextNode('To go on, type '));
        lab.appendChild(el('strong', '', o.type));
        input = el('input', 'field');
        input.type = 'text'; input.autocomplete = 'off'; input.spellcheck = false; input.autocapitalize = 'none';
        input.setAttribute('aria-label', 'Type ' + o.type + ' to confirm');
        dlg.appendChild(lab); dlg.appendChild(input);
      }
      var row = el('div', 'jj-ask-row');
      var no = el('button', 'fm-btn', o.cancel || 'Cancel'); no.type = 'button';
      var yes = el('button', 'fm-btn ' + (o.danger ? 'jj-confirm-go' : 'fm-primary'), o.confirm || 'Confirm'); yes.type = 'button';
      if (input) { yes.disabled = true; input.addEventListener('input', function () { yes.disabled = input.value.trim() !== o.type; }); }
      function finish(v) { if (done) { return; } done = true; if (dlg.open) { dlg.close(); } resolve(v); }
      no.addEventListener('click', function () { finish(false); });
      function confirmed() { return box ? { checked: !!box.checked } : true; }
      yes.addEventListener('click', function () { if (!yes.disabled) { finish(confirmed()); } });
      if (input) { input.addEventListener('keydown', function (e) { if (e.key === 'Enter' && !yes.disabled) { e.preventDefault(); finish(confirmed()); } }); }
      dlg.addEventListener('cancel', function () { done = done || false; });
      dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } finish(false); });
      row.appendChild(no); row.appendChild(yes);
      dlg.appendChild(row);
      document.body.appendChild(dlg);
      dlg.showModal();
      (input || no).focus();
    });
  }

  // A dialog like the others: a title, a close button, and what build() puts in the body.
  function modal(title, build, cls) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask jj-dbmodal ' + (cls || '');
    // The title and the close button stay at the top, the buttons at the bottom; only the middle scrolls.
    var head = el('div', 'jj-dhead');
    head.appendChild(el('h2', 'd jj-dtitle', title));
    var x = el('button', 'jj-dclose');
    x.type = 'button'; x.setAttribute('aria-label', 'Close');
    x.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    x.addEventListener('click', function () { dlg.close(); });
    head.appendChild(x);
    var body = el('div', 'jj-dscroll');
    var foot = el('div', 'jj-dactions');
    build(body, function () { dlg.close(); });
    // What the builder put at the top level of the body as an action or a message goes to the fixed bottom.
    Array.prototype.slice.call(body.children).forEach(function (n) {
      if (n.classList.contains('jj-addgo') || n.classList.contains('jj-ask-row') || n.classList.contains('jj-dfoot') || n.classList.contains('jj-dmsg')) { foot.appendChild(n); }
    });
    dlg.appendChild(head); dlg.appendChild(body); dlg.appendChild(foot);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    document.body.appendChild(dlg);
    dlg.showModal();
    return dlg;
  }

  // Official brand marks, the path data of the simple-icons project (CC0 1.0, v13.21.0),
  // each in its brand colour. Names and logos belong to their owners; they only say which
  // product a choice sets up.
  var BRAND = {
    html5: ['#E34F26', 'M1.5 0h21l-1.91 21.563L11.977 24l-8.564-2.438L1.5 0zm7.031 9.75l-.232-2.718 10.059.003.23-2.622L5.412 4.41l.698 8.01h9.126l-.326 3.426-2.91.804-2.955-.81-.188-2.11H6.248l.33 4.171L12 19.351l5.379-1.443.744-8.157H8.531z'],
    php: ['#777BB4', 'M7.01 10.207h-.944l-.515 2.648h.838c.556 0 .97-.105 1.242-.314.272-.21.455-.559.55-1.049.092-.47.05-.802-.124-.995-.175-.193-.523-.29-1.047-.29zM12 5.688C5.373 5.688 0 8.514 0 12s5.373 6.313 12 6.313S24 15.486 24 12c0-3.486-5.373-6.312-12-6.312zm-3.26 7.451c-.261.25-.575.438-.917.551-.336.108-.765.164-1.285.164H5.357l-.327 1.681H3.652l1.23-6.326h2.65c.797 0 1.378.209 1.744.628.366.418.476 1.002.33 1.752a2.836 2.836 0 0 1-.305.847c-.143.255-.33.49-.561.703zm4.024.715l.543-2.799c.063-.318.039-.536-.068-.651-.107-.116-.336-.174-.687-.174H11.46l-.704 3.625H9.388l1.23-6.327h1.367l-.327 1.682h1.218c.767 0 1.295.134 1.586.401s.378.7.263 1.299l-.572 2.944h-1.389zm7.597-2.265a2.782 2.782 0 0 1-.305.847c-.143.255-.33.49-.561.703a2.44 2.44 0 0 1-.917.551c-.336.108-.765.164-1.286.164h-1.18l-.327 1.682h-1.378l1.23-6.326h2.649c.797 0 1.378.209 1.744.628.366.417.477 1.001.331 1.751zM17.766 10.207h-.943l-.516 2.648h.838c.557 0 .971-.105 1.242-.314.272-.21.455-.559.551-1.049.092-.47.049-.802-.125-.995s-.524-.29-1.047-.29z'],
    wordpress: ['#21759B', 'M21.469 6.825c.84 1.537 1.318 3.3 1.318 5.175 0 3.979-2.156 7.456-5.363 9.325l3.295-9.527c.615-1.54.82-2.771.82-3.864 0-.405-.026-.78-.07-1.11m-7.981.105c.647-.03 1.232-.105 1.232-.105.582-.075.514-.93-.067-.899 0 0-1.755.135-2.88.135-1.064 0-2.85-.15-2.85-.15-.585-.03-.661.855-.075.885 0 0 .54.061 1.125.09l1.68 4.605-2.37 7.08L5.354 6.9c.649-.03 1.234-.1 1.234-.1.585-.075.516-.93-.065-.896 0 0-1.746.138-2.874.138-.2 0-.438-.008-.69-.015C4.911 3.15 8.235 1.215 12 1.215c2.809 0 5.365 1.072 7.286 2.833-.046-.003-.091-.009-.141-.009-1.06 0-1.812.923-1.812 1.914 0 .89.513 1.643 1.06 2.531.411.72.89 1.643.89 2.977 0 .915-.354 1.994-.821 3.479l-1.075 3.585-3.9-11.61.001.014zM12 22.784c-1.059 0-2.081-.153-3.048-.437l3.237-9.406 3.315 9.087c.024.053.05.101.078.149-1.12.393-2.325.609-3.582.609M1.211 12c0-1.564.336-3.05.935-4.39L7.29 21.709C3.694 19.96 1.212 16.271 1.211 12M12 0C5.385 0 0 5.385 0 12s5.385 12 12 12 12-5.385 12-12S18.615 0 12 0'],
    laravel: ['#FF2D20', 'M23.642 5.43a.364.364 0 01.014.1v5.149c0 .135-.073.26-.189.326l-4.323 2.49v4.934a.378.378 0 01-.188.326L9.93 23.949a.316.316 0 01-.066.027c-.008.002-.016.008-.024.01a.348.348 0 01-.192 0c-.011-.002-.02-.008-.03-.012-.02-.008-.042-.014-.062-.025L.533 18.755a.376.376 0 01-.189-.326V2.974c0-.033.005-.066.014-.098.003-.012.01-.02.014-.032a.369.369 0 01.023-.058c.004-.013.015-.022.023-.033l.033-.045c.012-.01.025-.018.037-.027.014-.012.027-.024.041-.034H.53L5.043.05a.375.375 0 01.375 0L9.93 2.647h.002c.015.01.027.021.04.033l.038.027c.013.014.02.03.033.045.008.011.02.021.025.033.01.02.017.038.024.058.003.011.01.021.013.032.01.031.014.064.014.098v9.652l3.76-2.164V5.527c0-.033.004-.066.013-.098.003-.01.01-.02.013-.032a.487.487 0 01.024-.059c.007-.012.018-.02.025-.033.012-.015.021-.03.033-.043.012-.012.025-.02.037-.028.014-.01.026-.023.041-.032h.001l4.513-2.598a.375.375 0 01.375 0l4.513 2.598c.016.01.027.021.042.031.012.01.025.018.036.028.013.014.022.03.034.044.008.012.019.021.024.033.011.02.018.04.024.06.006.01.012.021.015.032zm-.74 5.032V6.179l-1.578.908-2.182 1.256v4.283zm-4.51 7.75v-4.287l-2.147 1.225-6.126 3.498v4.325zM1.093 3.624v14.588l8.273 4.761v-4.325l-4.322-2.445-.002-.003H5.04c-.014-.01-.025-.021-.04-.031-.011-.01-.024-.018-.035-.027l-.001-.002c-.013-.012-.021-.025-.031-.04-.01-.011-.021-.022-.028-.036h-.002c-.008-.014-.013-.031-.02-.047-.006-.016-.014-.027-.018-.043a.49.49 0 01-.008-.057c-.002-.014-.006-.027-.006-.041V5.789l-2.18-1.257zM5.23.81L1.47 2.974l3.76 2.164 3.758-2.164zm1.956 13.505l2.182-1.256V3.624l-1.58.91-2.182 1.255v9.435zm11.581-10.95l-3.76 2.163 3.76 2.163 3.759-2.164zm-.376 4.978L16.21 7.087 14.63 6.18v4.283l2.182 1.256 1.58.908zm-8.65 9.654l5.514-3.148 2.756-1.572-3.757-2.163-4.323 2.489-3.941 2.27z'],
    symfony: ['currentColor', 'M24 12c0 6.628-5.372 12-12 12S0 18.628 0 12 5.372 0 12 0s12 5.372 12 12zm-6.753-7.561c-1.22.042-2.283.715-3.075 1.644-.878 1.02-1.461 2.229-1.881 3.461-.753-.614-1.332-1.414-2.539-1.761-.966-.297-2.015-.105-2.813.514-.41.319-.71.757-.861 1.254-.36 1.176.381 2.225.719 2.6l.737.79c.15.154.519.56.339 1.138-.193.631-.951 1.037-1.732.799-.348-.106-.848-.366-.734-.73.045-.15.152-.263.21-.391.052-.11.077-.194.095-.242.141-.465-.053-1.07-.551-1.223-.465-.143-.939-.03-1.125.566-.209.68.117 1.913 1.86 2.449 2.04.628 3.765-.484 4.009-1.932.153-.907-.255-1.582-1.006-2.447l-.612-.677c-.371-.37-.497-1.002-.114-1.485.324-.409.785-.584 1.539-.379 1.103.3 1.594 1.063 2.412 1.68-.338 1.11-.56 2.223-.759 3.222l-.123.746c-.585 3.07-1.033 4.757-2.194 5.726-.234.166-.57.416-1.073.434-.266.005-.352-.176-.355-.257-.006-.184.15-.271.255-.353.154-.083.39-.224.372-.674-.016-.532-.456-.994-1.094-.973-.477.017-1.203.465-1.176 1.286.028.85.819 1.485 2.012 1.444.638-.021 2.062-.281 3.464-1.949 1.633-1.911 2.09-4.101 2.434-5.706l.383-2.116c.213.024.441.042.69.048 2.032.044 3.049-1.01 3.064-1.776.01-.464-.304-.921-.744-.91-.386.009-.718.278-.806.654-.094.428.646.813.068 1.189-.41.266-1.146.452-2.184.3l.188-1.042c.386-1.976.859-4.407 2.661-4.467.132-.007.612.006.623.323.003.105-.022.134-.147.375-.115.155-.174.345-.168.537.017.504.4.836.957.816.743-.023.955-.748.945-1.119-.032-.874-.952-1.424-2.17-1.386z'],
    nextcloud: ['#0082C9', 'M12.018 6.537c-2.5 0-4.6 1.712-5.241 4.015-.56-1.232-1.793-2.105-3.225-2.105A3.569 3.569 0 0 0 0 12a3.569 3.569 0 0 0 3.552 3.553c1.432 0 2.664-.874 3.224-2.106.641 2.304 2.742 4.016 5.242 4.016 2.487 0 4.576-1.693 5.231-3.977.569 1.21 1.783 2.067 3.198 2.067A3.568 3.568 0 0 0 24 12a3.569 3.569 0 0 0-3.553-3.553c-1.416 0-2.63.858-3.199 2.067-.654-2.284-2.743-3.978-5.23-3.977zm0 2.085c1.878 0 3.378 1.5 3.378 3.378 0 1.878-1.5 3.378-3.378 3.378A3.362 3.362 0 0 1 8.641 12c0-1.878 1.5-3.378 3.377-3.378zm-8.466 1.91c.822 0 1.467.645 1.467 1.468s-.644 1.467-1.467 1.468A1.452 1.452 0 0 1 2.085 12c0-.823.644-1.467 1.467-1.467zm16.895 0c.823 0 1.468.645 1.468 1.468s-.645 1.468-1.468 1.468A1.452 1.452 0 0 1 18.98 12c0-.823.644-1.467 1.467-1.467z'],
    joomla: ['#5091CD', 'M16.719 14.759L14.22 17.26l-2.37 2.37-.462.466c-1.368 1.365-3.297 1.83-5.047 1.397-.327 1.424-1.604 2.49-3.13 2.49C1.438 23.983 0 22.547 0 20.772c0-1.518 1.055-2.789 2.469-3.123-.446-1.76.016-3.705 1.396-5.08l.179-.18 2.37 2.37-.184.181c-.769.779-.769 2.024 0 2.789.771.78 2.022.78 2.787 0l.465-.465 2.367-2.371 2.502-2.506 2.368 2.372zm.924 6.652c-1.822.563-3.885.12-5.328-1.318l-.18-.185 2.365-2.369.18.184c.771.768 2.018.768 2.787 0 .765-.765.769-2.01-.004-2.781l-.466-.465-2.365-2.37-2.502-2.503 2.37-2.369 2.499 2.505 2.367 2.37.464.464c1.365 1.36 1.846 3.278 1.411 5.021 1.56.224 2.759 1.56 2.759 3.18 0 1.784-1.439 3.21-3.209 3.21-1.545 0-2.851-1.096-3.135-2.565l-.013-.009zM6.975 9.461l2.508-2.505 2.37-2.369.462-.461C13.74 2.7 15.772 2.251 17.58 2.79c.212-1.561 1.555-2.775 3.179-2.775 1.772 0 3.211 1.437 3.211 3.209 0 1.631-1.216 2.978-2.79 3.186.519 1.799.068 3.816-1.35 5.234l-.182.184-2.369-2.369.184-.184c.769-.77.769-2.016 0-2.783-.766-.766-2.011-.768-2.781.003l-.462.461-2.37 2.369-2.505 2.502-2.37-2.366zm-2.653 2.647l-.461-.462C2.43 10.215 1.986 8.17 2.529 6.358 1.1 6.029.03 4.754.03 3.224.03 1.454 1.47.015 3.24.015c1.596 0 2.92 1.166 3.17 2.691 1.73-.405 3.626.065 4.979 1.415l.184.185-2.37 2.37-.183-.181c-.77-.765-2.016-.765-2.785 0-.771.781-.77 2.025-.005 2.79l.465.466 2.37 2.369 2.505 2.505-2.367 2.37-2.51-2.505-2.371-2.37v-.012z'],
    n8n: ['#EA4B71', 'M21.4737 5.6842c-1.1772 0-2.1663.8051-2.4468 1.8947h-2.8955c-1.235 0-2.289.893-2.492 2.111l-.1038.623a1.263 1.263 0 0 1-1.246 1.0555H11.289c-.2805-1.0896-1.2696-1.8947-2.4468-1.8947s-2.1663.8051-2.4467 1.8947H4.973c-.2805-1.0896-1.2696-1.8947-2.4468-1.8947C1.1311 9.4737 0 10.6047 0 12s1.131 2.5263 2.5263 2.5263c1.1772 0 2.1663-.8051 2.4468-1.8947h1.4223c.2804 1.0896 1.2696 1.8947 2.4467 1.8947 1.1772 0 2.1663-.8051 2.4468-1.8947h1.0008a1.263 1.263 0 0 1 1.2459 1.0555l.1038.623c.203 1.218 1.257 2.111 2.492 2.111h.3692c.2804 1.0895 1.2696 1.8947 2.4468 1.8947 1.3952 0 2.5263-1.131 2.5263-2.5263s-1.131-2.5263-2.5263-2.5263c-1.1772 0-2.1664.805-2.4468 1.8947h-.3692a1.263 1.263 0 0 1-1.246-1.0555l-.1037-.623A2.52 2.52 0 0 0 13.9607 12a2.52 2.52 0 0 0 .821-1.4794l.1038-.623a1.263 1.263 0 0 1 1.2459-1.0555h2.8955c.2805 1.0896 1.2696 1.8947 2.4468 1.8947 1.3952 0 2.5263-1.131 2.5263-2.5263s-1.131-2.5263-2.5263-2.5263m0 1.2632a1.263 1.263 0 0 1 1.2631 1.2631 1.263 1.263 0 0 1-1.2631 1.2632 1.263 1.263 0 0 1-1.2632-1.2632 1.263 1.263 0 0 1 1.2632-1.2631M2.5263 10.7368A1.263 1.263 0 0 1 3.7895 12a1.263 1.263 0 0 1-1.2632 1.2632A1.263 1.263 0 0 1 1.2632 12a1.263 1.263 0 0 1 1.2631-1.2632m6.3158 0A1.263 1.263 0 0 1 10.1053 12a1.263 1.263 0 0 1-1.2632 1.2632A1.263 1.263 0 0 1 7.579 12a1.263 1.263 0 0 1 1.2632-1.2632m10.1053 3.7895a1.263 1.263 0 0 1 1.2631 1.2632 1.263 1.263 0 0 1-1.2631 1.2631 1.263 1.263 0 0 1-1.2632-1.2631 1.263 1.263 0 0 1 1.2632-1.2632'],
    go: ['#00ADD8', 'M1.811 10.231c-.047 0-.058-.023-.035-.059l.246-.315c.023-.035.081-.058.128-.058h4.172c.046 0 .058.035.035.07l-.199.303c-.023.036-.082.07-.117.07zM.047 11.306c-.047 0-.059-.023-.035-.058l.245-.316c.023-.035.082-.058.129-.058h5.328c.047 0 .07.035.058.07l-.093.28c-.012.047-.058.07-.105.07zm2.828 1.075c-.047 0-.059-.035-.035-.07l.163-.292c.023-.035.07-.07.117-.07h2.337c.047 0 .07.035.07.082l-.023.28c0 .047-.047.082-.082.082zm12.129-2.36c-.736.187-1.239.327-1.963.514-.176.046-.187.058-.34-.117-.174-.199-.303-.327-.548-.444-.737-.362-1.45-.257-2.115.175-.795.514-1.204 1.274-1.192 2.22.011.935.654 1.706 1.577 1.835.795.105 1.46-.175 1.987-.77.105-.13.198-.27.315-.434H10.47c-.245 0-.304-.152-.222-.35.152-.362.432-.97.596-1.274a.315.315 0 01.292-.187h4.253c-.023.316-.023.631-.07.947a4.983 4.983 0 01-.958 2.29c-.841 1.11-1.94 1.8-3.33 1.986-1.145.152-2.209-.07-3.143-.77-.865-.655-1.356-1.52-1.484-2.595-.152-1.274.222-2.419.993-3.424.83-1.086 1.928-1.776 3.272-2.02 1.098-.2 2.15-.07 3.096.571.62.41 1.063.97 1.356 1.648.07.105.023.164-.117.2m3.868 6.461c-1.064-.024-2.034-.328-2.852-1.029a3.665 3.665 0 01-1.262-2.255c-.21-1.32.152-2.489.947-3.529.853-1.122 1.881-1.706 3.272-1.95 1.192-.21 2.314-.095 3.33.595.923.63 1.496 1.484 1.648 2.605.198 1.578-.257 2.863-1.344 3.962-.771.783-1.718 1.273-2.805 1.495-.315.06-.63.07-.934.106zm2.78-4.72c-.011-.153-.011-.27-.034-.387-.21-1.157-1.274-1.81-2.384-1.554-1.087.245-1.788.935-2.045 2.033-.21.912.234 1.835 1.075 2.21.643.28 1.285.244 1.905-.07.923-.48 1.425-1.228 1.484-2.233z'],
    nodedotjs: ['#5FA04E', 'M11.998,24c-0.321,0-0.641-0.084-0.922-0.247l-2.936-1.737c-0.438-0.245-0.224-0.332-0.08-0.383 c0.585-0.203,0.703-0.25,1.328-0.604c0.065-0.037,0.151-0.023,0.218,0.017l2.256,1.339c0.082,0.045,0.197,0.045,0.272,0l8.795-5.076 c0.082-0.047,0.134-0.141,0.134-0.238V6.921c0-0.099-0.053-0.192-0.137-0.242l-8.791-5.072c-0.081-0.047-0.189-0.047-0.271,0 L3.075,6.68C2.99,6.729,2.936,6.825,2.936,6.921v10.15c0,0.097,0.054,0.189,0.139,0.235l2.409,1.392 c1.307,0.654,2.108-0.116,2.108-0.89V7.787c0-0.142,0.114-0.253,0.256-0.253h1.115c0.139,0,0.255,0.112,0.255,0.253v10.021 c0,1.745-0.95,2.745-2.604,2.745c-0.508,0-0.909,0-2.026-0.551L2.28,18.675c-0.57-0.329-0.922-0.945-0.922-1.604V6.921 c0-0.659,0.353-1.275,0.922-1.603l8.795-5.082c0.557-0.315,1.296-0.315,1.848,0l8.794,5.082c0.57,0.329,0.924,0.944,0.924,1.603 v10.15c0,0.659-0.354,1.273-0.924,1.604l-8.794,5.078C12.643,23.916,12.324,24,11.998,24z M19.099,13.993 c0-1.9-1.284-2.406-3.987-2.763c-2.731-0.361-3.009-0.548-3.009-1.187c0-0.528,0.235-1.233,2.258-1.233 c1.807,0,2.473,0.389,2.747,1.607c0.024,0.115,0.129,0.199,0.247,0.199h1.141c0.071,0,0.138-0.031,0.186-0.081 c0.048-0.054,0.074-0.123,0.067-0.196c-0.177-2.098-1.571-3.076-4.388-3.076c-2.508,0-4.004,1.058-4.004,2.833 c0,1.925,1.488,2.457,3.895,2.695c2.88,0.282,3.103,0.703,3.103,1.269c0,0.983-0.789,1.402-2.642,1.402 c-2.327,0-2.839-0.584-3.011-1.742c-0.02-0.124-0.126-0.215-0.253-0.215h-1.137c-0.141,0-0.254,0.112-0.254,0.253 c0,1.482,0.806,3.248,4.655,3.248C17.501,17.007,19.099,15.91,19.099,13.993z'],
    python: ['#3776AB', 'M14.25.18l.9.2.73.26.59.3.45.32.34.34.25.34.16.33.1.3.04.26.02.2-.01.13V8.5l-.05.63-.13.55-.21.46-.26.38-.3.31-.33.25-.35.19-.35.14-.33.1-.3.07-.26.04-.21.02H8.77l-.69.05-.59.14-.5.22-.41.27-.33.32-.27.35-.2.36-.15.37-.1.35-.07.32-.04.27-.02.21v3.06H3.17l-.21-.03-.28-.07-.32-.12-.35-.18-.36-.26-.36-.36-.35-.46-.32-.59-.28-.73-.21-.88-.14-1.05-.05-1.23.06-1.22.16-1.04.24-.87.32-.71.36-.57.4-.44.42-.33.42-.24.4-.16.36-.1.32-.05.24-.01h.16l.06.01h8.16v-.83H6.18l-.01-2.75-.02-.37.05-.34.11-.31.17-.28.25-.26.31-.23.38-.2.44-.18.51-.15.58-.12.64-.1.71-.06.77-.04.84-.02 1.27.05zm-6.3 1.98l-.23.33-.08.41.08.41.23.34.33.22.41.09.41-.09.33-.22.23-.34.08-.41-.08-.41-.23-.33-.33-.22-.41-.09-.41.09zm13.09 3.95l.28.06.32.12.35.18.36.27.36.35.35.47.32.59.28.73.21.88.14 1.04.05 1.23-.06 1.23-.16 1.04-.24.86-.32.71-.36.57-.4.45-.42.33-.42.24-.4.16-.36.09-.32.05-.24.02-.16-.01h-8.22v.82h5.84l.01 2.76.02.36-.05.34-.11.31-.17.29-.25.25-.31.24-.38.2-.44.17-.51.15-.58.13-.64.09-.71.07-.77.04-.84.01-1.27-.04-1.07-.14-.9-.2-.73-.25-.59-.3-.45-.33-.34-.34-.25-.34-.16-.33-.1-.3-.04-.25-.02-.2.01-.13v-5.34l.05-.64.13-.54.21-.46.26-.38.3-.32.33-.24.35-.2.35-.14.33-.1.3-.06.26-.04.21-.02.13-.01h5.84l.69-.05.59-.14.5-.21.41-.28.33-.32.27-.35.2-.36.15-.36.1-.35.07-.32.04-.28.02-.21V6.07h2.09l.14.01zm-6.47 14.25l-.23.33-.08.41.08.41.23.33.33.23.41.08.41-.08.33-.23.23-.33.08-.41-.08-.41-.23-.33-.33-.23-.41-.08-.41.08z']
  };
  var NS = 'http://www.w3.org/2000/svg';
  function mark(name, size) {
    var b = BRAND[name], svg = document.createElementNS(NS, 'svg');
    svg.setAttribute('viewBox', '0 0 24 24'); svg.setAttribute('width', size); svg.setAttribute('height', size);
    svg.setAttribute('aria-hidden', 'true');
    var path = document.createElementNS(NS, 'path');
    path.setAttribute('d', b[1]); path.setAttribute('fill', b[0]);
    svg.appendChild(path);
    return svg;
  }
  // Marks that no product owns (a proxy, balancing): drawn here, in the text colour.
  function plain(kind, size) {
    var svg = document.createElementNS(NS, 'svg');
    svg.setAttribute('viewBox', '0 0 24 24'); svg.setAttribute('width', size || 22); svg.setAttribute('height', size || 22);
    svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('fill', 'none'); svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '2'); svg.setAttribute('stroke-linecap', 'round'); svg.setAttribute('stroke-linejoin', 'round');
    var d = kind === 'proxy' ? 'M3 12h14M13 6l6 6-6 6' : 'M12 3v6M12 9L5 15M12 9l7 6M5 15v4M19 15v4';
    var path = document.createElementNS(NS, 'path'); path.setAttribute('d', d); svg.appendChild(path);
    return svg;
  }

  // The mark and name of what a site runs, from what the panel records about it.
  var KIND_NAMES = { static: 'Static', php: 'PHP', proxy: 'Proxy', app: 'App', balance: 'Balance' };
  var PRODUCT_NAMES = { wordpress: 'WordPress', laravel: 'Laravel', symfony: 'Symfony', nextcloud: 'Nextcloud', joomla: 'Joomla', n8n: 'n8n' };
  function siteLogo(s, size) {
    var name = '', mk = null;
    if (s.product && BRAND[s.product]) { name = PRODUCT_NAMES[s.product]; mk = s.product; }
    else if (s.kind === 'app') { mk = s.runtime === 'node' ? 'nodedotjs' : s.runtime === 'python' ? 'python' : 'go'; name = s.runtime === 'node' ? 'Node.js' : s.runtime === 'python' ? 'Python' : 'Go'; }
    else if (s.kind === 'php') { mk = 'php'; name = 'PHP'; }
    else if (s.kind === 'static') { mk = 'html5'; name = 'Static'; }
    else { name = KIND_NAMES[s.kind] || s.kind; }
    return { name: name, node: mk ? mark(mk, size) : plain(s.kind === 'balance' ? 'balance' : 'proxy', size) };
  }

  // A short line, with the long explanation folded away until someone wants it.
  function more(summary, paragraphs, label) {
    var d = document.createElement('details');
    d.className = 'jj-more';
    var s = document.createElement('summary');
    s.textContent = label || 'Details';
    var lead = el('p', 'jj-act-sub', summary);
    d.appendChild(s);
    (Array.isArray(paragraphs) ? paragraphs : [paragraphs]).forEach(function (t) { d.appendChild(el('p', 'jj-act-sub', t)); });
    var wrap = el('div', 'jj-morewrap');
    wrap.appendChild(lead); wrap.appendChild(d);
    return wrap;
  }

  return { more: more, mark: mark, plain: plain, siteLogo: siteLogo, card: card, copy: copy, reveal: reveal, tile: tile, tiles: tiles, emptyState: emptyState, listState: listState, ask: ask, copyText: copyText, modal: modal, select: select, get: get, post: post, el: el, when: when, askCode: askCode, confirm2FA: confirm2FA, go: go, paginate: paginate, menu: menu, isMenuOpenIn: isMenuOpenIn, toast: toast, enhance: enhance, withCode: withCode, csrf: function () { return csrf; } };
})();
