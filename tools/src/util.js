// Shared by the Logs and Settings pages.
window.JJ = (function () {
  'use strict';
  var csrf = '';

  function get(path) {
    return fetch(path, { credentials: 'same-origin' }).then(function (r) {
      if (r.status === 401) { window.location.replace('/login'); return null; }
      if (r.status === 403) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          if (j.code === 'must_change_password' && window.location.pathname !== '/account') { window.location.replace('/account'); }
          return { error: 403 };
        });
      }
      return r.ok ? r.json() : { error: r.status };
    });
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
  });

  function post(path, body) {
    return ready.then(function () {
      return fetch(path, {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' },
        body: JSON.stringify(body || {})
      });
    }).then(function (r) {
      if (r.status === 401) { window.location.replace('/login'); }
      return r.json().catch(function () { return {}; }).then(function (j) { return { status: r.status, data: j }; });
    });
  }
  get('/api/v1/settings').then(function (j) {
    var v = document.getElementById('ver');
    if (j && j.version && v) { v.textContent = 'Server Panel \u00b7 v' + j.version; }
  });
  get('/api/v1/system').then(function (j) {
    var h = document.getElementById('host');
    if (j && j.hostname && h) { h.textContent = j.hostname; }
  });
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
