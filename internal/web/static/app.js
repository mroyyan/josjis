(function () {
  'use strict';
  var csrf = '';
  function $(id) { return document.getElementById(id); }

  function api(path) {
    return fetch(path, { credentials: 'same-origin' }).then(function (r) {
      if (r.status === 401) { window.location.replace('/login'); return null; }
      return r.ok ? r.json() : null;
    });
  }

  function fmtUptime(s) {
    var d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
    return 'Uptime ' + (d ? d + ' d ' : '') + (h || d ? h + ' h ' : '') + m + ' m';
  }

  api('/api/v1/me').then(function (j) {
    if (!j) { return; }
    csrf = j.csrf;
    $('who').textContent = j.user.username + ' · ' + j.user.role;
    // The signed-in account as a round avatar before the sign-out button (util.js does the same on the other pages).
    var out = $('logout'), name = j.user.username;
    if (out && name && !document.getElementById('jj-avatar')) {
      var tints = ['#CFFF4A', '#B79CFF', '#FF9F6B', '#9ED8FF'], sum = 0, i;
      for (i = 0; i < name.length; i++) { sum += name.charCodeAt(i); }
      var a = document.createElement('a');
      a.id = 'jj-avatar'; a.className = 'jj-avatar'; a.href = '/account';
      a.textContent = name.charAt(0).toUpperCase();
      a.style.setProperty('--jj-tint', tints[sum % tints.length]);
      a.title = name + ' · ' + j.user.role;
      a.setAttribute('aria-label', 'Account of ' + name + ', ' + j.user.role);
      out.parentNode.insertBefore(a, out);
    }
  });

  api('/api/v1/settings').then(function (j) {
    if (j && j.version) { $('ver').textContent = 'Server Panel \u00b7 v' + j.version; }
  });

  api('/api/v1/system').then(function (j) {
    if (!j) { return; }
    if (j.hostname) { $('host').textContent = j.hostname; }
    if (typeof j.uptime_seconds === 'number') { $('uptime').textContent = fmtUptime(j.uptime_seconds); }
    if (j.load) { $('load').textContent = 'Load ' + j.load.join(' '); }
    if (j.mem_total_kb) {
      var used = j.mem_total_kb - (j.mem_available_kb || 0);
      var gb = function (kb) { return kb / 1048576; };
      $('mem-used').textContent = gb(used).toFixed(1);
      $('mem-sub').textContent = 'of ' + gb(j.mem_total_kb).toFixed(1) + ' GB' + (j.swap_total_kb ? '' : ' · no swap');
      $('mem-bar').style.width = Math.round(100 * used / j.mem_total_kb) + '%';
    }
    var h = $('headline');
    h.textContent = 'Your server';
    h.appendChild(document.createElement('br'));
    var accent = document.createElement('span');
    accent.className = 'ucad0bd'; // the accent colour of the headline's second line
    accent.textContent = 'is up.';
    h.appendChild(accent);
  });

  $('logout').addEventListener('click', function () {
    fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
    }).then(function () { window.location.replace('/login'); });
  });
})();
