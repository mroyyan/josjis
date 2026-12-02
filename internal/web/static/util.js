// Shared by the Logs and Settings pages.
window.JJ = (function () {
  'use strict';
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

  var ready = get('/api/v1/me').then(function (j) {
    if (j && j.csrf) { csrf = j.csrf; }
    avatar(j);
  });

  // Who is signed in: a round avatar with the initial, before the sign-out
  // button, linking to the account page.
  function avatar(j) {
    var out = document.getElementById('logout');
    var name = j && j.user && j.user.username || j && j.username;
    if (!out || !name || document.getElementById('jj-avatar')) { return; }
    var role = j.user && j.user.role || j.role || '';
    var tints = ['#CFFF4A', '#B79CFF', '#FF9F6B', '#9ED8FF'];
    var sum = 0;
    for (var i = 0; i < name.length; i++) { sum += name.charCodeAt(i); }
    var a = document.createElement('a');
    a.id = 'jj-avatar';
    a.className = 'jj-avatar';
    a.href = '/account';
    a.textContent = name.charAt(0).toUpperCase();
    a.style.setProperty('--jj-tint', tints[sum % tints.length]);
    a.title = name + (role ? ' · ' + role : '');
    a.setAttribute('aria-label', 'Account of ' + name + (role ? ', ' + role : ''));
    out.parentNode.insertBefore(a, out);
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
    if (j && j.version && v) { v.textContent = 'Server Panel \u00b7 v' + j.version; }
  });
  get('/api/v1/system').then(function (j) {
    var h = document.getElementById('host');
    if (j && j.hostname && h) { h.textContent = j.hostname; }
  });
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

  var hostBtn = document.getElementById('host');
  if (hostBtn && hostBtn.parentNode && hostBtn.parentNode.tagName === 'BUTTON') {
    hostBtn.parentNode.removeAttribute('tabindex');
    hostBtn.parentNode.title = 'Choose which server to manage';
    hostBtn.parentNode.addEventListener('click', function () { window.location.assign('/servers'); });
  }
  var out = document.getElementById('logout');
  if (out) {
    out.addEventListener('click', function () {
      fetch('/api/v1/auth/logout', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
      }).then(function () { window.location.replace('/login'); });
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
      if (!multiple && o.value === opts.value) { i.checked = true; }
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
    document.addEventListener('click', function (e) { if (!details.contains(e.target)) { details.open = false; } });
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && details.open) { details.open = false; summary.focus(); } });
    refresh();
    return {
      values: values,
      value: function () { return values()[0] || ''; },
      reset: function () { inputs.forEach(function (i) { i.checked = !multiple && i.value === opts.value; }); refresh(); }
    };
  }

  return { select: select, get: get, post: post, el: el, when: when, csrf: function () { return csrf; } };
})();
