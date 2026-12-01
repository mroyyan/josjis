// Shared by the Logs and Settings pages.
window.JJ = (function () {
  'use strict';
  var csrf = '';

  function get(path) {
    return fetch(path, { credentials: 'same-origin' }).then(function (r) {
      if (r.status === 401) { window.location.replace('/login'); return null; }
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
  get('/api/v1/system').then(function (j) {
    if (j && j.hostname) { document.getElementById('host').textContent = j.hostname; }
  });
  document.getElementById('logout').addEventListener('click', function () {
    fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
    }).then(function () { window.location.replace('/login'); });
  });

  return { get: get, post: post, el: el, when: when, csrf: function () { return csrf; } };
})();
