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

  api('/api/v1/settings').then(function (j) {
    if (j && j.version) { $('ver').textContent = 'Server Panel \u00b7 v' + j.version; if (window.JJHdr) { window.JJHdr.save({ ver: $('ver').textContent }); } }
  });

  api('/api/v1/system').then(function (j) {
    if (!j) { return; }
    if (j.hostname) { $('host').textContent = j.hostname; if (window.JJHdr) { window.JJHdr.save({ host: j.hostname }); } }
    var ipBtn = $('ip');
    if (ipBtn) {
      if (j.ip) {
        $('ip-text').textContent = j.ip;
        ipBtn.title = (j.ips && j.ips.length > 1 ? 'Addresses: ' + j.ips.join(', ') + '. ' : '') + 'Click to copy ' + j.ip + '.';
        ipBtn.addEventListener('click', function () {
          var done = function () {
            ipBtn.classList.add('copied');
            $('ip-text').textContent = 'Copied';
            setTimeout(function () { ipBtn.classList.remove('copied'); $('ip-text').textContent = j.ip; }, 1400);
          };
          if (navigator.clipboard && navigator.clipboard.writeText) { navigator.clipboard.writeText(j.ip).then(done, function () { window.prompt('Copy this address:', j.ip); }); }
          else { window.prompt('Copy this address:', j.ip); }
        });
      } else { ipBtn.hidden = true; }
    }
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

  // util.js binds sign-out on the pages that have it; the dashboard does it only when it is alone.
  if (!window.JJ) $('logout').addEventListener('click', function () {
    fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
    }).then(function () { if (window.JJHdr) { window.JJHdr.forget(); } window.location.replace('/login'); });
  });
})();
