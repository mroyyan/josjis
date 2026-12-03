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

  return { card: card, copy: copy, reveal: reveal, tile: tile, tiles: tiles, emptyState: emptyState, listState: listState, ask: ask, copyText: copyText, modal: modal, select: select, get: get, post: post, el: el, when: when, askCode: askCode, confirm2FA: confirm2FA, go: go, paginate: paginate, menu: menu, isMenuOpenIn: isMenuOpenIn, toast: toast, enhance: enhance, withCode: withCode, csrf: function () { return csrf; } };
})();
