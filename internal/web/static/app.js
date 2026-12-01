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
    $('headline').innerHTML = '';
    $('headline').appendChild(document.createTextNode('Your server'));
    $('headline').appendChild(document.createElement('br'));
    $('headline').appendChild(document.createTextNode('is up.'));
  });

  $('logout').addEventListener('click', function () {
    fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
    }).then(function () { window.location.replace('/login'); });
  });
})();
