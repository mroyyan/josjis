// Uptime: monitors of this server's sites and of public hosts, their last 90
// days, the optional public status page and its incident notes. Everything is
// built with textContent; nothing from the server is ever written as HTML.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('uptime');
  if (!box) { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var data = null, role = '', sites = [];
  var isAdmin = function () { return role === 'admin'; };

  function send(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function stamp(ts) { return ts ? new Date(ts * 1000).toLocaleString() : 'never'; }
  function pct(v) { return v < 0 ? 'no data' : (Math.round(v * 100) / 100).toFixed(2) + '%'; }
  function target(m) {
    if (m.type === 'tcp') { return 'TCP ' + m.host + ':' + m.port; }
    if (m.type === 'ping') { return 'Ping ' + m.host; }
    return m.scheme + '://' + m.host + (m.port ? ':' + m.port : '') + m.path;
  }
  var STATUS = { up: ['Up', 'jj-chk-ok'], down: ['Down', 'jj-chk-bad'], unknown: ['Waiting', 'jj-chk-info'], paused: ['Paused', 'jj-chk-info'] };

  function bars(days) {
    var b = el('div', 'jj-up-bars');
    b.setAttribute('role', 'img');
    b.setAttribute('aria-label', 'Daily uptime over the last 90 days');
    days.forEach(function (d) {
      var s = el('span', 'jj-up-d ' + (d.pct < 0 ? 'jj-up-none' : d.pct >= 99.9 ? 'jj-up-ok' : d.pct >= 95 ? 'jj-up-warn' : 'jj-up-bad'));
      s.title = d.day + (d.pct < 0 ? ': no data' : ': ' + (Math.round(d.pct * 100) / 100) + '%');
      b.appendChild(s);
    });
    return b;
  }

  function fail(msg) { J.toast(msg, true); }
  function done(r, ok) {
    if (r.status < 200 || r.status > 299) { fail((r.data && r.data.error) || 'That did not work.'); return false; }
    if (ok) { J.toast(ok); }
    return true;
  }

  // ---- Monitor dialog ----------------------------------------------------------
  function monitorDialog(m) {
    var edit = !!m;
    m = m || { name: '', type: 'http', source: 'site', host: '', scheme: 'https', port: 0, path: '/', expect_status: 0, keyword: '', interval: 5, enabled: true, public: false, group: '' };
    J.modal(edit ? 'Change monitor' : 'Add monitor', function (body, close) {
      function row(label, node, hint) {
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        body.appendChild(r); return r;
      }
      function input(v, ph) { var i = el('input', 'field'); i.type = 'text'; i.value = v == null ? '' : v; i.autocomplete = 'off'; i.spellcheck = false; if (ph) { i.placeholder = ph; } return i; }
      function sel(options, value, label) { var h = el('div', 'scopes'); var s = J.select(h, { options: options, value: value, label: label }); return { host: h, s: s }; }
      var name = input(m.name, 'Website'); row('Name', name, 'Shown on the status page when the monitor is public. Up to 60 characters.');
      var ping = (data && data.ping) || { available: false, count: 3 };
      var types = [{ value: 'http', label: 'Web address (HTTP or HTTPS)' }, { value: 'tcp', label: 'TCP port' }];
      // A ping monitor can always be edited; a new one only where the system allows it.
      if (ping.available || m.type === 'ping') { types.push({ value: 'ping', label: 'Ping (ICMP echo)' }); }
      var type = sel(types, m.type, 'Type'); row('Check', type.host, ping.available ? '' : 'Ping is not offered: ' + (ping.reason || 'this system does not allow it') + '. See docs/uptime.md.');
      var src = sel([{ value: 'site', label: 'A website on this server' }, { value: 'host', label: 'A public host name' }], m.source, 'What to check'); row('Target', src.host, 'Only this server’s websites, or a public host name you type. Addresses, private networks and this machine are refused, and again whenever the check connects.');
      var dl = el('datalist'); dl.id = 'jj-up-sites';
      sites.forEach(function (d) { var o = el('option'); o.value = d; dl.appendChild(o); });
      var host = input(m.host, 'www.example.com'); host.setAttribute('list', 'jj-up-sites'); row('Host name', host).appendChild(dl);
      var scheme = sel([{ value: 'https', label: 'https' }, { value: 'http', label: 'http' }], m.scheme || 'https', 'Scheme'); var rScheme = row('Scheme', scheme.host);
      var port = input(m.port ? String(m.port) : '', 'default'); port.inputMode = 'numeric'; var rPort = row('Port', port, 'Empty means 80 or 443. A TCP check needs a port.');
      var path = input(m.path || '/', '/'); var rPath = row('Path', path, 'Starts with /. Fetched with GET; redirects are followed up to three times, to public addresses only.');
      var status = input(m.expect_status ? String(m.expect_status) : '', 'any 2xx or 3xx'); status.inputMode = 'numeric'; var rStatus = row('Expected status', status);
      var direct = sel([{ value: 'dns', label: 'Through its public address (DNS)' }, { value: 'direct', label: 'This server directly' }], m.direct ? 'direct' : 'dns', 'Connect'); var rDirect = row('Connect', direct.host, 'For a website whose DNS does not point here yet. The request goes to this server on port 80 or 443 with the site name, so the certificate is still checked.');
      var kw = input(m.keyword, 'optional'); var rKw = row('Must contain', kw, 'Text that must appear in the first 64 KB of the page.');
      var rPing = row('Ping', el('div', 'jj-fhint', ping.count + ' echo requests, each waited for 2 seconds. The check fails only when none of them is answered; the time shown is the mean round trip, and lost requests are kept in the history.'));
      var iv = sel([1, 2, 5, 10, 15, 30, 60].map(function (n) { return { value: String(n), label: n === 1 ? 'Every minute' : 'Every ' + n + ' minutes' }; }), String(m.interval), 'Interval'); row('How often', iv.host, 'Down after two failed checks in a row; up again after one that passes.');
      var grp = input(m.group, 'Services'); row('Group', grp, 'How components are grouped on the status page.');
      var pub = sel([{ value: 'no', label: 'Private (only here)' }, { value: 'yes', label: 'Shown on the public status page' }], m.public ? 'yes' : 'no', 'Public'); row('Public', pub.host);
      var en = sel([{ value: 'on', label: 'On' }, { value: 'off', label: 'Paused' }], m.enabled ? 'on' : 'off', 'Checking'); row('Checking', en.host);
      function refresh() {
        var http = type.s.value() === 'http', isPing = type.s.value() === 'ping';
        [rScheme, rPath, rStatus, rKw].forEach(function (r) { r.hidden = !http; });
        rPort.hidden = isPing; rPing.hidden = !isPing;
        rDirect.hidden = !(http && src.s.value() === 'site');
      }
      type.host.addEventListener('change', refresh); src.host.addEventListener('change', refresh); refresh();
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', edit ? 'Save' : 'Add monitor'); go.type = 'button';
      go.addEventListener('click', function () {
        var http = type.s.value() === 'http';
        var p = port.value.trim(), st = status.value.trim();
        if ((p && !/^[0-9]{1,5}$/.test(p)) || (st && !/^[0-9]{3}$/.test(st))) { msg.textContent = 'The port and the status are numbers.'; return; }
        var b = { name: name.value, type: type.s.value(), source: src.s.value(), host: host.value.trim().toLowerCase(), interval: parseInt(iv.s.value(), 10), enabled: en.s.value() === 'on', public: pub.s.value() === 'yes', group: grp.value };
        if (p && b.type !== 'ping') { b.port = parseInt(p, 10); }
        if (http && b.source === 'site' && direct.s.value() === 'direct') { b.direct = true; }
        if (http) { b.scheme = scheme.s.value(); b.path = path.value || '/'; if (st) { b.expect_status = parseInt(st, 10); } if (kw.value) { b.keyword = kw.value; } }
        go.disabled = true; msg.textContent = '';
        send(edit ? 'PUT' : 'POST', '/api/v1/uptime/monitors' + (edit ? '/' + encodeURIComponent(m.id) : ''), b).then(function (r) {
          go.disabled = false;
          if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save the monitor.'; return; }
          close(); J.toast(edit ? 'Saved.' : 'Monitor added. The first check runs within a minute.'); load();
        });
      });
      body.appendChild(go);
    });
  }

  function historyDialog(m) {
    J.modal('Recent checks: ' + m.name, function (body) {
      var list = (m.checks || []).slice().reverse();
      if (!list.length) { body.appendChild(el('p', 'jj-dtext', 'No checks yet.')); return; }
      var pre = el('pre', 'jj-logbox');
      pre.textContent = list.map(function (c) { return stamp(c.t) + '  ' + (c.ok ? 'OK    ' : 'FAILED') + '  ' + c.ms + ' ms' + (c.code ? '  HTTP ' + c.code : '') + (m.type === 'ping' ? '  lost ' + (c.lost || 0) + '/' + ((data.ping && data.ping.count) || 3) : '') + (c.err ? '  ' + c.err : ''); }).join('\n');
      body.appendChild(pre);
    });
  }

  // ---- Monitors ----------------------------------------------------------------
  function monitorCard() {
    var c = J.card('Monitors', 'Checked from this server by the panel');
    var acts = el('div', 'jj-certcf');
    if (isAdmin()) {
      var add = el('button', 'fm-btn fm-primary', 'Add monitor'); add.type = 'button';
      add.addEventListener('click', function () {
        if (data.monitors.length >= data.limits.monitors) { fail('That is the most monitors: ' + data.limits.monitors + '.'); return; }
        monitorDialog(null);
      });
      acts.appendChild(add);
    }
    c.appendChild(acts);
    if (!data.monitors.length) { c.appendChild(el('div', 'jj-empty', 'No monitors yet. Add one to see when a site or service stops answering; an alert goes to your notification webhook.')); return c; }
    var list = el('div', 'jj-up-list');
    data.monitors.forEach(function (m) {
      var r = el('div', 'jj-up-row');
      var head = el('div', 'jj-up-head');
      var nm = el('div', 'jj-up-name'); nm.appendChild(el('strong', '', m.name));
      var st = STATUS[m.status] || STATUS.unknown;
      nm.appendChild(el('span', 'jj-chkpill ' + st[1], st[0]));
      if (m.public) { nm.appendChild(el('span', 'jj-chkpill jj-chk-info', 'Public')); }
      head.appendChild(nm);
      var info = el('div', 'jj-up-info');
      info.appendChild(el('small', '', target(m)));
      info.appendChild(el('small', '', '90 days: ' + pct(m.uptime) + ' · every ' + m.interval + ' min · last check ' + stamp(m.last_run) + (m.last_ms ? ' (' + m.last_ms + ' ms)' : '')));
      if (m.note) { info.appendChild(el('small', 'jj-up-note', m.note)); }
      head.appendChild(info);
      r.appendChild(head);
      r.appendChild(bars(m.days));
      var a = el('div', 'jj-certacts');
      function btn(label, fn, cls) { var b = el('button', 'envlink' + (cls ? ' ' + cls : ''), label); b.type = 'button'; b.addEventListener('click', fn); a.appendChild(b); return b; }
      var now = btn('Check now', function () {
        now.disabled = true;
        send('POST', '/api/v1/uptime/monitors/' + encodeURIComponent(m.id) + '/check').then(function (x) {
          now.disabled = false;
          if (done(x)) { var ck = x.data.check; J.toast(x.data.note || (ck && ck.ok ? 'The check passed (' + ck.ms + ' ms).' : 'The check failed: ' + (ck && ck.err || 'unknown') + '.'), !!(ck && !ck.ok)); load(); }
        });
      });
      btn('History', function () { historyDialog(m); });
      if (isAdmin()) {
        btn('Change', function () { monitorDialog(m); });
        btn('Delete', function () {
          J.ask({ title: 'Delete the monitor “' + m.name + '”?', text: 'Its history (90 days of results) is deleted with it.', confirm: 'Delete monitor', danger: true }).then(function (ok) {
            if (!ok) { return; }
            send('DELETE', '/api/v1/uptime/monitors/' + encodeURIComponent(m.id)).then(function (x) { if (done(x, 'Monitor deleted.')) { load(); } });
          });
        }, 'jj-danger');
      }
      r.appendChild(a);
      list.appendChild(r);
    });
    c.appendChild(list);
    return c;
  }

  // ---- Status page -------------------------------------------------------------
  function pageCard() {
    var c = J.card('Public status page', 'Off until you turn it on');
    c.appendChild(el('p', 'jj-fhint', 'A page anyone can open without signing in, at /status of a host name you publish. It shows the monitors marked Public by their name and group, the 90-day bars and the notes below, and nothing else: no addresses, paths, errors or history. The panel itself stays private; see docs/uptime.md for how to publish only this page.'));
    function row(label, node) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); c.appendChild(r); }
    var onH = el('div', 'scopes');
    var on = J.select(onH, { options: [{ value: 'off', label: 'Off' }, { value: 'on', label: 'On' }], value: data.page.enabled ? 'on' : 'off', label: 'Status page' });
    row('Status page', onH);
    var title = el('input', 'field'); title.type = 'text'; title.value = data.page.title || ''; title.maxLength = 60; row('Title', title);
    var intro = el('textarea', 'field jj-textarea'); intro.rows = 3; intro.maxLength = 300; intro.value = data.page.intro || ''; row('Introduction', intro);
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);
    var save = el('button', 'fm-btn fm-primary', 'Save'); save.type = 'button';
    save.disabled = !isAdmin();
    save.addEventListener('click', function () {
      save.disabled = true; msg.textContent = '';
      J.withCode(function () { return send('PUT', '/api/v1/uptime/page', { enabled: on.value() === 'on', title: title.value, intro: intro.value }); }).then(function (r) {
        save.disabled = !isAdmin();
        if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save.'; return; }
        J.toast(on.value() === 'on' ? 'The status page is on.' : 'The status page is off.'); load();
      }).catch(function (e) { save.disabled = !isAdmin(); if (e && e.message !== 'Cancelled.') { msg.textContent = e.message; } });
    });
    c.appendChild(save);
    if (data.page.enabled) {
      var link = el('a', 'fm-btn', 'Open /status'); link.href = data.status_path; link.target = '_blank'; link.rel = 'noopener noreferrer';
      c.appendChild(link);
    }
    return c;
  }

  // ---- Incident notes ----------------------------------------------------------
  var IST = [['investigating', 'Investigating'], ['identified', 'Identified'], ['monitoring', 'Monitoring'], ['resolved', 'Resolved']];
  function incidentDialog(inc) {
    var edit = !!inc;
    inc = inc || { title: '', body: '', status: 'investigating' };
    J.modal(edit ? 'Change note' : 'New incident note', function (body, close) {
      function row(label, node) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); body.appendChild(r); }
      var t = el('input', 'field'); t.type = 'text'; t.value = inc.title; t.maxLength = 100; row('Title', t);
      var sh = el('div', 'scopes'); var s = J.select(sh, { options: IST.map(function (x) { return { value: x[0], label: x[1] }; }), value: inc.status, label: 'Status' }); row('Status', sh);
      var b = el('textarea', 'field jj-textarea'); b.rows = 4; b.maxLength = 1000; b.value = inc.body || ''; row('Text', b);
      body.appendChild(el('div', 'jj-fhint', 'Plain text, shown publicly if the status page is on. Do not put internal addresses or secrets here.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        send(edit ? 'PUT' : 'POST', '/api/v1/uptime/incidents' + (edit ? '/' + encodeURIComponent(inc.id) : ''), { title: t.value, body: b.value, status: s.value() }).then(function (r) {
          go.disabled = false;
          if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save.'; return; }
          close(); J.toast('Saved.'); load();
        });
      });
      body.appendChild(go);
    });
  }

  function incidentCard() {
    var c = J.card('Incident notes', 'Written by you, shown on the status page');
    if (isAdmin()) {
      var add = el('button', 'fm-btn fm-primary', 'New note'); add.type = 'button';
      add.addEventListener('click', function () { incidentDialog(null); });
      var w = el('div', 'jj-certcf'); w.appendChild(add); c.appendChild(w);
    }
    if (!data.incidents.length) { c.appendChild(el('div', 'jj-empty', 'No notes.')); return c; }
    data.incidents.forEach(function (i) {
      var r = el('div', 'jj-up-row');
      var h = el('div', 'jj-up-head');
      var nm = el('div', 'jj-up-name'); nm.appendChild(el('strong', '', i.title));
      nm.appendChild(el('span', 'jj-chkpill ' + (i.status === 'resolved' ? 'jj-chk-ok' : 'jj-chk-warn'), (IST.filter(function (x) { return x[0] === i.status; })[0] || [0, i.status])[1]));
      h.appendChild(nm);
      h.appendChild(el('small', '', 'Updated ' + stamp(i.updated)));
      r.appendChild(h);
      if (i.body) { r.appendChild(el('div', 'jj-act-sub jj-up-body', i.body)); }
      if (isAdmin()) {
        var a = el('div', 'jj-certacts');
        var e = el('button', 'envlink', 'Change'); e.type = 'button'; e.addEventListener('click', function () { incidentDialog(i); }); a.appendChild(e);
        var d = el('button', 'envlink jj-danger', 'Delete'); d.type = 'button';
        d.addEventListener('click', function () {
          J.ask({ title: 'Delete this note?', text: 'It disappears from the status page too.', confirm: 'Delete note', danger: true }).then(function (ok) {
            if (!ok) { return; }
            send('DELETE', '/api/v1/uptime/incidents/' + encodeURIComponent(i.id)).then(function (x) { if (done(x, 'Note deleted.')) { load(); } });
          });
        });
        a.appendChild(d); r.appendChild(a);
      }
      c.appendChild(r);
    });
    return c;
  }

  function tileRow() {
    var ms = data.monitors || [];
    var up = ms.filter(function (m) { return m.status === 'up'; }).length;
    var down = ms.filter(function (m) { return m.status === 'down'; }).length;
    var vals = ms.map(function (m) { return m.uptime; }).filter(function (v) { return v >= 0; });
    var avg = vals.length ? vals.reduce(function (a, b) { return a + b; }, 0) / vals.length : -1;
    var last = ms.reduce(function (a, m) { return Math.max(a, m.last_run || 0); }, 0);
    var pub = ms.filter(function (m) { return m.public; }).length;
    return J.tiles([
      { key: 'up', color: down ? 'orange' : 'lime', label: 'Monitors up', value: ms.length ? up + ' / ' + ms.length : '0', sub: !ms.length ? 'Add a monitor to start.' : down ? down + (down === 1 ? ' is down.' : ' are down.') : 'Everything answers.' },
      { key: 'avg', color: 'purple', label: 'Uptime, 90 days', value: avg < 0 ? '–' : (Math.round(avg * 10) / 10) + '%', sub: 'Average of all monitors.' },
      { key: 'last', color: 'yellow', label: 'Last check', value: last ? new Date(last * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '–', sub: last ? new Date(last * 1000).toLocaleDateString() : 'Nothing has run yet.' },
      { key: 'page', color: 'dark', label: 'Status page', value: data.page && data.page.enabled ? 'On' : 'Off', sub: pub + (pub === 1 ? ' public monitor.' : ' public monitors.') }
    ]);
  }

  function draw() {
    box.textContent = '';
    box.appendChild(tileRow());
    box.appendChild(monitorCard());
    box.appendChild(pageCard());
    box.appendChild(incidentCard());
  }

  function load() {
    return J.get('/api/v1/uptime').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Uptime monitoring is not available here. If another server is selected in the header, choose this server.')); return; }
      data = j; draw();
    });
  }

  Promise.all([J.get('/api/v1/me'), J.get('/api/v1/sites')]).then(function (a) {
    role = a[0] && a[0].user ? a[0].user.role : '';
    sites = ((a[1] && a[1].sites) || []).map(function (s) { return s.domain; }).filter(Boolean);
    load();
  });
  setInterval(function () { if (!document.hidden && !document.querySelector('dialog[open]')) { load(); } }, 60000);
})();
