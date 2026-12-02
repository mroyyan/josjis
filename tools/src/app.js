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
          var legacy = function () {
            var ta = document.createElement('textarea');
            ta.value = j.ip; ta.setAttribute('readonly', ''); ta.style.position = 'fixed'; ta.style.opacity = '0';
            document.body.appendChild(ta); ta.select();
            var ok = false;
            try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
            document.body.removeChild(ta);
            if (ok) { done(); }
          };
          if (navigator.clipboard && navigator.clipboard.writeText) { navigator.clipboard.writeText(j.ip).then(done, legacy); }
          else { legacy(); }
        });
      } else { ipBtn.hidden = true; }
    }
    if (typeof j.uptime_seconds === 'number') { $('uptime').textContent = fmtUptime(j.uptime_seconds); }
    if (j.distro) { $('load').textContent = j.distro; }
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

  // ---- Live tiles: CPU, disk, network, services, last backup -----------------
  function bytes(n) {
    var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)) + ' ' + u[i];
  }
  function rate(n) { return bytes(n) + '/s'; }
  var lastNet = null, upHist = [], downHist = [];
  var SVGNS = 'http://www.w3.org/2000/svg', W = 300, H = 70, KEEP = 60;
  function netChart() {
    var sec = document.querySelector('.u5v4a8g');
    if (!sec) { return; }
    var svg = sec.querySelector('svg.jj-netchart');
    if (!svg) {
      svg = document.createElementNS(SVGNS, 'svg');
      svg.setAttribute('class', 'jj-netchart');
      svg.setAttribute('viewBox', '0 0 ' + W + ' ' + H);
      svg.setAttribute('preserveAspectRatio', 'none');
      svg.setAttribute('role', 'img');
      svg.setAttribute('aria-label', 'Network speed over the last five minutes');
      ['jj-netdown', 'jj-netup'].forEach(function (c) {
        var l = document.createElementNS(SVGNS, 'polyline');
        l.setAttribute('class', c); l.setAttribute('fill', 'none');
        svg.appendChild(l);
      });
      sec.appendChild(svg);
    }
    var max = Math.max.apply(null, upHist.concat(downHist).concat([1024]));
    var pts = function (h) {
      return h.map(function (v, i) {
        var x = W - ((h.length - 1 - i) * W) / (KEEP - 1);
        return x.toFixed(1) + ',' + (H - 3 - (v / max) * (H - 8)).toFixed(1);
      }).join(' ');
    };
    svg.querySelector('.jj-netup').setAttribute('points', pts(upHist));
    svg.querySelector('.jj-netdown').setAttribute('points', pts(downHist));
  }
  function tiles(j) {
    if (j.cpu_cores && j.load) {
      var l1 = parseFloat(j.load[0]), pct = Math.min(999, Math.round(100 * l1 / j.cpu_cores));
      $('cpu-val').textContent = pct; $('cpu-unit').textContent = '%';
      var sub = document.querySelector('.u1y2y3nt .u16w21p');
      if (sub) { sub.textContent = 'Load ' + j.load[0] + ' on ' + j.cpu_cores + (j.cpu_cores === 1 ? ' core' : ' cores'); }
    }
    if (j.disk_total) {
      var dp = Math.round(100 * j.disk_used / j.disk_total);
      $('disk-val').textContent = dp; $('disk-unit').textContent = '%';
      $('disk-bar').style.setProperty('width', dp + '%');
      $('disk-sub').textContent = bytes(j.disk_used) + ' of ' + bytes(j.disk_total) + ' used';
    }
    if (typeof j.net_rx === 'number') {
      var now = Date.now();
      if (lastNet && now > lastNet.t && j.net_rx >= lastNet.rx && j.net_tx >= lastNet.tx) {
        var dt = (now - lastNet.t) / 1000;
        var up = (j.net_tx - lastNet.tx) / dt, down = (j.net_rx - lastNet.rx) / dt;
        $('net-up').textContent = rate(up);
        $('net-down').textContent = rate(down);
        upHist.push(up); downHist.push(down);
        if (upHist.length > KEEP) { upHist.shift(); downHist.shift(); }
        netChart();
      }
      lastNet = { t: now, rx: j.net_rx, tx: j.net_tx };
    }
  }
  function pollSystem() {
    if (document.hidden) { return; }
    api('/api/v1/system').then(function (j) { if (j) { tiles(j); } });
  }
  setInterval(pollSystem, 5000);
  api('/api/v1/system').then(function (j) { if (j) { tiles(j); } });

  api('/api/v1/components').then(function (j) {
    var box = $('services');
    if (!j || !j.components || !box) { return; }
    var list = j.components.filter(function (c) { return c.installed && c.service; });
    if (!list.length) { return; }
    box.textContent = '';
    var all = $('svc-all');
    if (all) { all.hidden = false; }
    list.slice(0, 5).forEach(function (c) {
      var row = document.createElement('div'); row.className = 'jj-svcrow';
      var dot = document.createElement('span'); dot.className = 'jj-svcdot';
      var name = document.createElement('span'); name.className = 'jj-svcname'; name.textContent = c.name;
      var st = document.createElement('span'); st.className = 'jj-svcstate'; st.textContent = '…';
      row.appendChild(dot); row.appendChild(name); row.appendChild(st);
      box.appendChild(row);
      api('/api/v1/services/' + encodeURIComponent(c.service)).then(function (s) {
        var on = s && s.state === 'active';
        st.textContent = s ? (on ? 'running' : s.state) : 'unknown';
        dot.classList.add(on ? 'on' : 'off');
      });
    });
  });

  api('/api/v1/backups').then(function (j) {
    var list = j && j.backups;
    if (!list || !list.length) { return; }
    var c = list[0].created || '';
    if (c.length < 13) { return; }
    $('lastbk').textContent = c.slice(0, 4) + '-' + c.slice(4, 6) + '-' + c.slice(6, 8) + ' ' + c.slice(9, 11) + ':' + c.slice(11, 13) + ' UTC';
    $('lastbk-sub').textContent = 'Encrypted · ' + bytes(list[0].size || 0);
  });

  // ---- Requests in the last 24 hours, from the sites' access logs --------------
  var SVGNS = 'http://www.w3.org/2000/svg';
  function reqChart(j) {
    var body = $('req-body');
    if (!body) { return; }
    if (!j || !j.recorded) {
      body.textContent = j && j.recorded === false ? 'No requests recorded yet. They show up here once a site has had visitors.' : 'Appears once a web server is installed.';
      return;
    }
    $('req-total').textContent = j.total.toLocaleString() + ' requests' + (j.status && j.status['5xx'] ? ' · ' + j.status['5xx'] + ' errors' : '');
    body.textContent = '';
    var W = 480, H = 120, n = j.buckets.length, max = Math.max.apply(null, j.buckets.map(function (b) { return b.n; }).concat([1]));
    var svg = document.createElementNS(SVGNS, 'svg');
    svg.setAttribute('class', 'jj-reqchart'); svg.setAttribute('viewBox', '0 0 ' + W + ' ' + H); svg.setAttribute('preserveAspectRatio', 'none');
    svg.setAttribute('role', 'img'); svg.setAttribute('aria-label', 'Requests per hour over the last 24 hours');
    var bw = W / n;
    j.buckets.forEach(function (b, i) {
      if (b.t < j.from) { return; }
      var h = Math.max(3, (b.n / max) * (H - 6));
      var r = document.createElementNS(SVGNS, 'rect');
      r.setAttribute('x', (i * bw + 1.5).toFixed(1)); r.setAttribute('y', (H - h).toFixed(1));
      r.setAttribute('width', Math.max(1, bw - 3).toFixed(1)); r.setAttribute('height', h.toFixed(1)); r.setAttribute('rx', '2');
      r.setAttribute('class', b.e ? 'jj-reqbar err' : b.n ? 'jj-reqbar' : 'jj-reqbar nil');
      var tt = document.createElementNS(SVGNS, 'title');
      tt.textContent = new Date(b.t * 1000).toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' }) + ': ' + b.n + ' requests' + (b.e ? ', ' + b.e + ' errors' : '');
      r.appendChild(tt);
      svg.appendChild(r);
    });
    body.appendChild(svg);
    var axis = document.createElement('div'); axis.className = 'jj-reqaxis';
    ['24 h ago', '12 h ago', 'Now'].forEach(function (s) { var x = document.createElement('span'); x.textContent = s; axis.appendChild(x); });
    body.appendChild(axis);
    if (j.from > j.buckets[0].t) {
      var note = document.createElement('div'); note.className = 'jj-reqnote';
      note.textContent = 'Counted from ' + new Date(j.from * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) + ': the log is longer than what is read.';
      body.appendChild(note);
    }
  }
  api('/api/v1/traffic').then(reqChart);

  // util.js binds sign-out on the pages that have it; the dashboard does it only when it is alone.
  if (!window.JJ) $('logout').addEventListener('click', function () {
    fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': csrf, 'X-Requested-With': 'josjis' }
    }).then(function () { if (window.JJHdr) { window.JJHdr.forget(); } window.location.replace('/login'); });
  });
})();
