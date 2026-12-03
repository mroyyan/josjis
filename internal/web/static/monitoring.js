// Monitoring: CPU, memory, disk and network over the last hour to two weeks,
// from the samples the panel takes once a minute, and the alert thresholds.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('mon');
  if (!box) { return; }
  var SVGNS = 'http://www.w3.org/2000/svg', W = 600, H = 160;
  var RANGES = [[1, '1 hour'], [24, '24 hours'], [168, '7 days'], [336, '14 days']];
  var hours = 24, data = null, alerts = null, role = '', timer = null;
  var charts = [];
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function svg(tag, cls) { var e = document.createElementNS(SVGNS, tag); if (cls) { e.setAttribute('class', cls); } return e; }

  function bytes(n) {
    var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)) + ' ' + u[i];
  }
  function pct(v) { return (Math.round(v) / 10).toFixed(v >= 1000 ? 0 : 1).replace(/\.0$/, '') + '%'; }
  function stamp(t) {
    var d = new Date(t * 1000);
    var hm = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    return hours <= 24 ? hm : d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' + hm;
  }

  // ---- Charts --------------------------------------------------------------
  // Each chart has one or two series; values come from a point with get(p).
  var DEFS = [
    { key: 'cpu', title: 'CPU', hint: 'Load against all cores', series: [{ cls: 'jj-sh-l1', get: function (p) { return p.cpu; } }], fmt: pct, max: function (m) { return Math.max(1000, m); }, alert: 'cpu_percent' },
    { key: 'mem', title: 'Memory', hint: 'In use, without caches', series: [{ cls: 'jj-sh-l1', get: function (p) { return p.mem; } }], fmt: pct, max: function () { return 1000; }, alert: 'mem_percent' },
    { key: 'disk', title: 'Disk', hint: 'Used space on /', series: [{ cls: 'jj-sh-l1', get: function (p) { return p.disk; } }], fmt: pct, max: function () { return 1000; }, alert: 'disk_percent' },
    { key: 'net', title: 'Network', hint: 'Download and upload', series: [
      { cls: 'jj-sh-l1', name: 'Down', get: function (p) { return p.rx; } },
      { cls: 'jj-sh-l2', name: 'Up', get: function (p) { return p.tx; } }
    ], fmt: function (v) { return bytes(v) + '/s'; }, max: function (m) { return Math.max(1024, m); } }
  ];

  function makeChart(def) {
    var c = J.card(def.title, def.hint);
    c.classList.add('jj-sh-chart');
    var now = el('div', 'd jj-sh-now', '–');
    var at = el('div', 'jj-sh-at', '');
    c.appendChild(now); c.appendChild(at);
    var wrap = el('div', 'jj-sh-plot');
    var s = svg('svg', 'jj-sh-svg');
    s.setAttribute('viewBox', '0 0 ' + W + ' ' + H);
    s.setAttribute('preserveAspectRatio', 'none');
    s.setAttribute('role', 'img');
    s.setAttribute('aria-label', def.title + ' over the chosen period');
    var grid = svg('g', 'jj-sh-grid');
    [0.25, 0.5, 0.75].forEach(function (f) {
      var l = svg('line'); l.setAttribute('x1', 0); l.setAttribute('x2', W);
      l.setAttribute('y1', (H * f).toFixed(1)); l.setAttribute('y2', (H * f).toFixed(1));
      grid.appendChild(l);
    });
    s.appendChild(grid);
    var th = svg('line', 'jj-sh-th'); th.setAttribute('x1', 0); th.setAttribute('x2', W); th.setAttribute('visibility', 'hidden');
    s.appendChild(th);
    var paths = def.series.map(function (sr) { var p = svg('path', 'jj-sh-line ' + sr.cls); p.setAttribute('fill', 'none'); s.appendChild(p); return p; });
    var cursor = svg('line', 'jj-sh-cursor'); cursor.setAttribute('y1', 0); cursor.setAttribute('y2', H); cursor.setAttribute('visibility', 'hidden');
    s.appendChild(cursor);
    wrap.appendChild(s);
    var top = el('span', 'jj-sh-ymax', '');
    wrap.appendChild(top);
    c.appendChild(wrap);
    var axis = el('div', 'jj-sh-axis');
    var a0 = el('span', '', ''), a1 = el('span', '', 'now');
    axis.appendChild(a0); axis.appendChild(a1);
    c.appendChild(axis);
    if (def.series.length > 1) {
      var legend = el('div', 'jj-sh-legend');
      def.series.forEach(function (sr) { var k = el('span', 'jj-sh-key ' + sr.cls, sr.name); legend.appendChild(k); });
      c.appendChild(legend);
    }
    var ch = { def: def, card: c, now: now, at: at, svg: s, paths: paths, th: th, cursor: cursor, top: top, a0: a0, max: 1 };
    s.addEventListener('mousemove', function (e) { hover(ch, e); });
    s.addEventListener('mouseleave', function () { cursor.setAttribute('visibility', 'hidden'); at.textContent = ''; current(ch); });
    return ch;
  }

  function xOf(t) { return ((t - data.from) / (data.to - data.from)) * W; }
  function yOf(ch, v) { return H - 2 - (Math.min(v, ch.max) / ch.max) * (H - 6); }
  function value(sr, p) { var v = sr.get(p); return typeof v === 'number' && v >= 0 ? v : null; }

  function current(ch) {
    var pts = data ? data.points : [];
    var last = pts[pts.length - 1];
    if (!last) { ch.now.textContent = '–'; return; }
    ch.now.textContent = ch.def.series.map(function (sr) {
      var v = value(sr, last);
      return (sr.name ? sr.name + ' ' : '') + (v === null ? '–' : ch.def.fmt(v));
    }).join(' · ');
  }

  function hover(ch, e) {
    if (!data || !data.points.length) { return; }
    var r = ch.svg.getBoundingClientRect();
    var t = data.from + ((e.clientX - r.left) / r.width) * (data.to - data.from);
    var best = null;
    data.points.forEach(function (p) { if (!best || Math.abs(p.t - t) < Math.abs(best.t - t)) { best = p; } });
    if (!best || Math.abs(best.t - t) > data.step * 3) { return; }
    var x = xOf(best.t).toFixed(1);
    ch.cursor.setAttribute('x1', x); ch.cursor.setAttribute('x2', x); ch.cursor.setAttribute('visibility', 'visible');
    ch.now.textContent = ch.def.series.map(function (sr) { var v = value(sr, best); return (sr.name ? sr.name + ' ' : '') + (v === null ? '–' : ch.def.fmt(v)); }).join(' · ');
    ch.at.textContent = stamp(best.t);
  }

  function draw(ch) {
    var pts = data.points, def = ch.def, m = 0;
    pts.forEach(function (p) { def.series.forEach(function (sr) { var v = value(sr, p); if (v !== null && v > m) { m = v; } }); });
    ch.max = def.max(m);
    def.series.forEach(function (sr, i) {
      var d = '', prev = null;
      pts.forEach(function (p) {
        var v = value(sr, p);
        if (v === null) { prev = null; return; }
        // A missing stretch (the panel was off) is drawn as a gap.
        var gap = !prev || p.t - prev.t > data.step * 2.5;
        d += (gap ? 'M' : 'L') + xOf(p.t).toFixed(1) + ' ' + yOf(ch, v).toFixed(1) + ' ';
        prev = p;
      });
      ch.paths[i].setAttribute('d', d.trim());
    });
    var limit = def.alert && alerts ? alerts[def.alert] : 0;
    if (limit && limit * 10 <= ch.max) {
      var y = yOf(ch, limit * 10).toFixed(1);
      ch.th.setAttribute('y1', y); ch.th.setAttribute('y2', y); ch.th.setAttribute('visibility', 'visible');
    } else {
      ch.th.setAttribute('visibility', 'hidden');
    }
    ch.top.textContent = def.fmt(ch.max);
    ch.a0.textContent = stamp(data.from);
    current(ch);
  }

  var tl = J.tiles([
    { key: 'cpu', color: 'lime', label: 'CPU peak', value: '–', sub: '…' },
    { key: 'mem', color: 'purple', label: 'Memory average', value: '–', sub: '…' },
    { key: 'disk', color: 'yellow', label: 'Disk used', value: '–', sub: '…' },
    { key: 'n', color: 'dark', label: 'Samples', value: '–', sub: 'One a minute, kept for 14 days.' }
  ]);
  function updateTiles() {
    var pts = (data && data.points) || [];
    var span = hours >= 24 ? (hours / 24 === 1 ? 'in the last 24 hours' : 'in the last ' + (hours / 24) + ' days') : 'in the last ' + hours + (hours === 1 ? ' hour' : ' hours');
    function vals(k) { return pts.map(function (p) { return p[k]; }).filter(function (v) { return typeof v === 'number' && v >= 0; }); }
    var cpu = vals('cpu'), mem = vals('mem'), disk = vals('disk');
    tl.set('cpu', cpu.length ? pct(Math.max.apply(null, cpu)) : '–', 'Highest load ' + span + '.');
    tl.set('mem', mem.length ? pct(mem.reduce(function (a, b) { return a + b; }, 0) / mem.length) : '–', 'Memory in use, on average ' + span + '.');
    tl.set('disk', disk.length ? pct(disk[disk.length - 1]) : '–', 'Space used on / now.');
    tl.set('n', pts.length, 'One a minute, kept for 14 days.');
  }
  function drawAll() {
    updateTiles();
    charts.forEach(draw);
    empty.hidden = !!(data && data.points.length);
  }

  function load() {
    return J.get('/api/v1/metrics?hours=' + hours).then(function (j) {
      if (!j) { return; }
      if (j.error) { empty.hidden = false; empty.textContent = 'The history could not be loaded.'; return; }
      data = j;
      drawAll();
    });
  }

  // ---- Alerts ------------------------------------------------------------------
  function alertCard() {
    var c = J.card('Alerts', 'Sent to the notification webhook');
    c.appendChild(el('p', 'jj-fhint', 'An alert is sent once when a value stays over its line, and once more when it is back to normal. 0 turns an alert off. The built-in alert when the disk is 90% full stays on.'));
    var form = el('div', 'jj-sh-form');
    var f = {};
    function field(key, label, hint, min, max) {
      var row = el('div', 'jj-frow');
      var id = 'jj-al-' + key;
      var l = el('label', 'jj-flabel', label); l.htmlFor = id;
      var i = el('input', 'field'); i.type = 'number'; i.id = id; i.min = min; i.max = max; i.step = 1; i.inputMode = 'numeric';
      row.appendChild(l); row.appendChild(i);
      if (hint) { row.appendChild(el('div', 'jj-fhint', hint)); }
      form.appendChild(row);
      f[key] = i;
    }
    field('cpu_percent', 'CPU load, %', 'Of all cores together; can be over 100.', 0, 1000);
    field('cpu_minutes', 'For minutes', 'How long the load must stay over the line.', 1, 60);
    field('mem_percent', 'Memory, %', 'For three minutes in a row.', 0, 99);
    field('disk_percent', 'Disk, %', '', 0, 99);
    c.appendChild(form);
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);
    var acts = el('div', 'jj-sh-acts');
    var save = el('button', 'fm-btn fm-primary', 'Save alerts'); save.type = 'button';
    var hooks = el('a', 'fm-btn', 'Notification settings'); hooks.href = '/notifications';
    acts.appendChild(save); acts.appendChild(hooks);
    c.appendChild(acts);
    function fill() {
      if (!alerts) { return; }
      Object.keys(f).forEach(function (k) { f[k].value = alerts[k]; });
      var admin = role === 'admin';
      Object.keys(f).forEach(function (k) { f[k].disabled = !admin; });
      save.disabled = !admin;
      if (!admin) { msg.textContent = 'Only administrators can change the alerts.'; }
    }
    save.addEventListener('click', function () {
      var body = {};
      for (var k in f) {
        var n = parseInt(f[k].value, 10);
        if (isNaN(n)) { msg.textContent = 'Fill in every number (0 turns an alert off).'; return; }
        body[k] = n;
      }
      save.disabled = true; msg.textContent = '';
      J.post('/api/v1/metrics/alerts', body).then(function (r) {
        save.disabled = false;
        if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save.'; return; }
        alerts = r.data; fill(); drawAll(); J.toast('Alerts saved.');
      });
    });
    return { card: c, fill: fill };
  }

  // ---- Page ------------------------------------------------------------------------
  var bar = el('div', 'jj-permbar');
  var tabs = el('div', 'jj-permfilters');
  RANGES.forEach(function (r) {
    var b = el('button', 'jj-permfilter' + (r[0] === hours ? ' on' : ''), r[1]);
    b.type = 'button';
    b.addEventListener('click', function () {
      hours = r[0];
      Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); });
      load();
    });
    tabs.appendChild(b);
  });
  bar.appendChild(tabs);
  box.appendChild(bar);
  var empty = el('div', 'jj-empty', 'No samples yet. The panel takes one every minute; the first ones appear shortly.');
  empty.hidden = true;
  box.appendChild(empty);
  var gridBox = el('div', 'jj-sh-charts');
  DEFS.forEach(function (d) { var ch = makeChart(d); charts.push(ch); gridBox.appendChild(ch.card); });
  box.appendChild(tl);
  box.appendChild(gridBox);
  var al = alertCard();
  box.appendChild(al.card);

  // ---- Prometheus --------------------------------------------------------------------
  function promCard() {
    var c = J.card('Prometheus', 'Scrape these numbers with your own Prometheus');
    c.appendChild(el('p', 'jj-fhint', 'Off until you turn it on. A scraper sends GET /api/v1/metrics/prometheus with an API token that has only the metrics:read scope (create one on the Tokens page); that token can do nothing else, and a signed-in browser cannot open the address. It reports CPU load, memory, disk, network totals, the number of sites, days left on each certificate, firing alerts and whether each service is up.'));
    var state = el('div', 'jj-sh-state', 'Loading…');
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert');
    var acts = el('div', 'jj-sh-acts');
    var btn = el('button', 'fm-btn fm-primary', '…'); btn.type = 'button'; btn.disabled = true;
    var tok = el('a', 'fm-btn', 'API tokens'); tok.href = '/tokens';
    acts.appendChild(btn); acts.appendChild(tok);
    [state, msg, acts].forEach(function (x) { c.appendChild(x); });
    var on = false;
    function show(v) { on = v; state.textContent = on ? 'On.' : 'Off.'; btn.textContent = on ? 'Turn off' : 'Turn on'; btn.disabled = role !== 'admin'; if (role !== 'admin') { msg.textContent = 'Only administrators can change this.'; } }
    btn.addEventListener('click', function () {
      btn.disabled = true; msg.textContent = '';
      J.withCode(function () {
        return fetch('/api/v1/metrics/prometheus/settings', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify({ enabled: !on }) })
          .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
      }).then(function (r) {
          if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save.'; btn.disabled = false; return; }
          show(r.data.enabled); J.toast(r.data.enabled ? 'Prometheus endpoint is on.' : 'Prometheus endpoint is off.');
        }).catch(function (e) { btn.disabled = false; if (e && e.message !== 'Cancelled.') { msg.textContent = e.message; } });
    });
    return { card: c, load: function () { J.get('/api/v1/metrics/prometheus/settings').then(function (j) { if (j && !j.error) { show(!!j.enabled); } else { state.textContent = 'Only administrators can see this.'; } }); } };
  }
  var pr = promCard();
  box.appendChild(pr.card);

  Promise.all([J.get('/api/v1/me'), J.get('/api/v1/metrics/alerts')]).then(function (a) {
    role = a[0] && a[0].user ? a[0].user.role : '';
    pr.load();
    if (a[1] && !a[1].error) { alerts = a[1]; al.fill(); if (data) { drawAll(); } }
  });
  load();
  timer = setInterval(function () { if (!document.hidden && hours <= 24) { load(); } }, 60000);
  void timer;
})();
