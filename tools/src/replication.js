// PostgreSQL replication on the Databases page: how replication stands on the
// server being managed, and assisted failover: the primary seen from several
// places, and a promote that is refused while anything still answers as the old
// primary. Nothing here promotes by itself.
(function () {
  'use strict';
  var J = window.JJ;
  var dbs = document.getElementById('dbs');
  if (!dbs || window.location.pathname !== '/databases') { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var host = document.getElementById('replication');
  if (!host) {
    host = el('div', 'jj-ov jj-replication');
    host.id = 'replication';
    host.setAttribute('data-jj-page', '');
    var after = dbs.closest('section') || dbs;
    after.parentNode.insertBefore(host, after.nextSibling);
  }
  var statusHost = el('div'), failHost = el('div'), mStatusHost = el('div'), mFailHost = el('div');
  host.appendChild(statusHost); host.appendChild(failHost);
  host.appendChild(mStatusHost); host.appendChild(mFailHost);
  var FO = '/api/v1/replication/failover';
  var MDB = '/api/v1/replication/mariadb';

  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  function bytesText(n) { return n == null ? '–' : n < 1024 ? n + ' B' : n < 1048576 ? Math.round(n / 1024) + ' KB' : (n / 1048576).toFixed(1) + ' MB'; }
  function name(n) { return n === 'local' ? 'This server' : n; }
  function send(method, path, body) {
    return J.withCode(function () {
      return fetch(path, {
        method: method, credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: JSON.stringify(body || {})
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }

  // ---- Status of the managed server -------------------------------------------
  function drawStatus(j) {
    statusHost.textContent = '';
    var c = J.card('Replication', 'PostgreSQL primary and replica on the server you are managing');
    if (!j || j.error) { c.appendChild(el('div', 'jj-act-sub', 'Replication could not be read.')); statusHost.appendChild(c); return; }
    if (!j.installed) {
      c.appendChild(el('div', 'jj-act-sub', 'PostgreSQL is not installed on this server.'));
      statusHost.appendChild(c); return;
    }
    var line = el('div', 'jj-scanlast');
    var good = j.running && (j.role !== 'replica' || j.receiver === 'streaming');
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + (good ? 'on' : 'off'), j.role === 'replica' ? 'Replica' : j.role === 'primary' ? 'Primary' : 'Standalone'));
    line.appendChild(el('small', '', 'PostgreSQL ' + (j.version || '') + (j.running ? ' is running' : ' is not running')));
    c.appendChild(line);
    if (j.role === 'replica') {
      c.appendChild(el('div', 'jj-act-sub', 'Receiving from ' + (j.primary || 'the primary') + ': ' + (j.receiver || 'not connected') + '. Received but not applied yet: ' + bytesText(j.backlog_bytes) + (j.last_change_seconds != null ? '. Last change applied ' + j.last_change_seconds + ' s ago (this grows while the primary is idle; it is not lag by itself)' : '') + '.'));
    } else if (j.role === 'primary') {
      if (!j.replicas || !j.replicas.length) { c.appendChild(el('div', 'jj-act-sub', 'No replica is connected.')); }
      (j.replicas || []).forEach(function (r) {
        c.appendChild(el('div', 'jj-wptask', r.address + ' · ' + r.state + (r.lag_bytes != null ? ' · ' + bytesText(r.lag_bytes) + ' behind' : '')));
      });
    } else {
      c.appendChild(el('div', 'jj-act-sub', 'No replication here. Set it up with josjis replication setup (see docs/replication.md); replication is not a backup.'));
    }
    statusHost.appendChild(c);
  }

  // ---- Assisted failover --------------------------------------------------------
  function probeLine(p) {
    if (!p || !p.attempted) { return null; }
    var t = p.error ? p.error : p.answered ? 'answers' : 'does not answer' + (p.reason ? ' (' + p.reason + ')' : '');
    return 'The primary’s database port, from ' + p.from + ': ' + t;
  }
  function nodeLine(label, n) {
    if (!n || !n.name) { return null; }
    if (!n.agent_answers) { return label + ' (' + name(n.name) + '): its agent does not answer'; }
    return label + ' (' + name(n.name) + '): ' + (n.installed ? (n.running ? 'PostgreSQL running as ' + n.role : 'PostgreSQL not running') : 'no PostgreSQL') + (n.receiver ? ', receiver ' + n.receiver : '');
  }

  function drawFailover(j) {
    failHost.textContent = '';
    var c = J.card('Assisted failover', 'Watches the primary and helps you promote the replica. It never promotes by itself');
    if (!j || j.error) { c.appendChild(el('div', 'jj-act-sub', 'The failover view could not be read.')); failHost.appendChild(c); return; }
    var plan = j.plan || { enabled: true, primary: 'local', replica: '', primary_addr: '' };
    function row(label, node, hint) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); } c.appendChild(r); return r; }
    var opts = j.servers.map(function (s) { return { value: s, label: name(s) }; });
    var priHost = el('div', 'scopes'), repHost = el('div', 'scopes');
    var pri = J.select(priHost, { options: opts, value: plan.primary || 'local', label: 'Primary' });
    var repOpts = opts.filter(function (o) { return o.value !== 'local'; }).concat(opts.filter(function (o) { return o.value === 'local'; }));
    var rep = J.select(repHost, { options: repOpts, value: plan.replica || repOpts[0].value, label: 'Replica' });
    row('Primary', priHost);
    row('Replica', repHost);
    var addr = el('input', 'field'); addr.placeholder = '10.0.0.2'; addr.value = plan.primary_addr || ''; addr.autocomplete = 'off'; addr.spellcheck = false;
    row('Primary’s private address', addr, 'The address the replica reaches the primary on (port 5432).');
    var onHost = el('div', 'scopes');
    var on = J.select(onHost, { options: [{ value: 'on', label: 'Watch and alert' }, { value: 'off', label: 'Off' }], value: plan.enabled ? 'on' : 'off', label: 'Watching' });
    row('Watching', onHost, 'An alert goes to your webhook when the primary has looked gone for two minutes from every place. Nothing is changed by the alert.');
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);
    var acts = el('div', 'jj-wptools jj-hooktools');
    var save = el('button', 'fm-btn fm-primary', 'Save');
    save.type = 'button';
    save.addEventListener('click', function () {
      save.disabled = true; msg.textContent = '';
      send('PUT', FO, { enabled: on.value() === 'on', primary: pri.value(), replica: rep.value(), primary_addr: addr.value.trim() }).then(function (r) {
        save.disabled = false;
        if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
        J.toast('Saved.'); load();
      }).catch(function (e) { save.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
    });
    var refresh = el('button', 'fm-btn', 'Check now');
    refresh.type = 'button';
    refresh.addEventListener('click', load);
    acts.appendChild(save); acts.appendChild(refresh);
    c.appendChild(acts);
    failHost.appendChild(c);

    if (!j.configured) { return; }
    var a = j.assessment, ev = j.evidence;
    var sc = J.card('What the panel sees now');
    if (j.error || !a) { sc.appendChild(el('div', 'jj-act-sub', j.error || 'Not checked.')); failHost.appendChild(sc); return; }
    var line = el('div', 'jj-scanlast');
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + (a.verdict === 'healthy' ? 'on' : 'off'), { healthy: 'Healthy', down: 'Primary looks down', suspect: 'Signs disagree', unknown: 'Cannot tell' }[a.verdict] || a.verdict));
    sc.appendChild(line);
    sc.appendChild(el('div', 'jj-act-sub', a.summary));
    [probeLine(ev.replica_probe), probeLine(ev.panel_probe), nodeLine('The primary’s own agent', ev.primary), nodeLine('The replica', ev.replica)].forEach(function (t) {
      if (t) { sc.appendChild(el('div', 'jj-wptask', t)); }
    });
    if (j.state && j.state.down_since) { sc.appendChild(el('div', 'jj-act-sub', 'First looked gone at ' + new Date(j.state.down_since * 1000).toLocaleTimeString() + (j.state.notified ? '; the alert was sent.' : '.'))); }
    if (!a.can_promote) {
      (a.blockers || []).forEach(function (b) { sc.appendChild(el('div', 'jj-act-sub', 'Not promotable: ' + b + '.')); });
    }
    (a.notes || []).forEach(function (n) { sc.appendChild(el('div', 'jj-act-sub', n)); });
    var pa = el('div', 'jj-wptools jj-hooktools');
    var pb = el('button', 'fm-btn fm-danger', 'Promote the replica…');
    pb.type = 'button'; pb.disabled = !a.can_promote;
    pb.title = a.can_promote ? '' : 'Refused while anything still answers as the primary';
    pb.addEventListener('click', promote);
    pa.appendChild(pb);
    sc.appendChild(pa);
    sc.appendChild(el('div', 'jj-act-sub', 'After a promote, rebuild the old primary as a replica of the new one before it is used again (see docs/replication.md).'));
    failHost.appendChild(sc);
  }

  function promote() {
    J.modal('Promote the replica?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The replica becomes a writable primary. This cannot be undone without rebuilding the old primary as a replica. The panel checks again just before, and refuses if anything still answers as the old primary.'));
      var lab = el('label', 'jj-dtext');
      var box = el('input'); box.type = 'checkbox';
      lab.appendChild(box);
      lab.appendChild(document.createTextNode(' I have made sure the old primary is switched off, or cut off from everything that writes to it.'));
      body.appendChild(lab);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Promote now');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!box.checked) { msg.textContent = 'Confirm that the old primary is off first.'; return; }
        go.disabled = true; msg.textContent = '';
        send('POST', FO + '/promote', { confirm_primary_off: true }).then(function (r) {
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'The replica was not promoted.'); }
          close(); J.toast('Promoted.');
          J.modal('The replica is now the primary', function (b2) { b2.appendChild(el('p', 'jj-dtext', (r.data && r.data.next) || 'Point your sites at it.')); });
          load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
      });
      body.appendChild(go);
    });
  }

  // ---- MariaDB ------------------------------------------------------------------
  function drawMariaStatus(j) {
    mStatusHost.textContent = '';
    var c = J.card('MariaDB replication', 'MariaDB primary and replica on the server you are managing (GTID, TLS, read-only replica)');
    if (!j || j.error && !j.role) { c.appendChild(el('div', 'jj-act-sub', 'MariaDB replication could not be read.')); mStatusHost.appendChild(c); return; }
    if (j.role === 'none') { c.appendChild(el('div', 'jj-act-sub', 'MariaDB is not installed on this server.')); mStatusHost.appendChild(c); return; }
    var line = el('div', 'jj-scanlast');
    var good = j.running && (j.role !== 'replica' || (j.io_running === 'Yes' && j.sql_running === 'Yes'));
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + (good ? 'on' : 'off'), j.role === 'replica' ? 'Replica' : j.role === 'primary' ? 'Primary' : 'Standalone'));
    line.appendChild(el('small', '', 'MariaDB ' + (j.version || '') + (j.running ? ' is running' : ' is not running') + (j.read_only ? ', read-only' : '')));
    c.appendChild(line);
    if (j.role === 'replica') {
      c.appendChild(el('div', 'jj-act-sub', 'Following ' + (j.primary || 'the primary') + '. I/O thread: ' + (j.io_running || '–') + ', SQL thread: ' + (j.sql_running || '–') + '. Behind: ' + (j.seconds_behind != null ? j.seconds_behind + ' s' : 'unknown') + '.'));
      c.appendChild(el('div', 'jj-wptask', 'GTID received ' + (j.gtid_io_pos || '–') + ' · applied ' + (j.gtid_slave_pos || '–') + (j.all_applied ? ' · everything received is applied' : '')));
      if (j.last_io_error) { c.appendChild(el('div', 'jj-act-sub', 'Last I/O error: ' + j.last_io_error)); }
      if (j.last_sql_error) { c.appendChild(el('div', 'jj-act-sub', 'Last SQL error: ' + j.last_sql_error)); }
      // The way out of a replica that can be neither promoted nor disabled.
      var ab = el('button', 'fm-btn fm-danger', 'Abandon this replica…');
      ab.type = 'button';
      ab.title = 'Turns replication off here for good; this server keeps its data and is no longer a copy';
      ab.addEventListener('click', function () { mariaAbandon(j); });
      var abs = el('div', 'jj-wptools jj-hooktools');
      abs.appendChild(ab);
      c.appendChild(abs);
    } else if (j.role === 'primary') {
      c.appendChild(el('div', 'jj-wptask', 'Binary log position ' + (j.gtid_binlog_pos || '–')));
      if (!j.replicas || !j.replicas.length) { c.appendChild(el('div', 'jj-act-sub', 'No replica is connected.')); }
      (j.replicas || []).forEach(function (r) { c.appendChild(el('div', 'jj-wptask', 'Replica connected from ' + r)); });
      if (j.copy_account) { c.appendChild(el('div', 'jj-act-sub', 'The temporary copy account is still there; set up again or disable to remove it.')); }
    } else {
      c.appendChild(el('div', 'jj-act-sub', 'No replication here. Set it up with josjis replication mariadb setup (see docs/replication.md); replication is not a backup.'));
    }
    mStatusHost.appendChild(c);
  }

  // Destructive for this server's role: it stops being a replica and stays a
  // standalone, writable server with the data it has. The primary is never touched.
  function mariaAbandon(j) {
    J.modal('Abandon this replica?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Replication is turned off on this server for good: it stops following ' + (j.primary || 'the primary') + ', its replication settings and TLS files are removed, it becomes writable and MariaDB restarts. It keeps the data it has now, which may be incomplete or have local changes, and it is no longer a copy of anything. The primary is not touched.'));
      body.appendChild(el('p', 'jj-dtext', 'Use it when the replica stopped (for example after a local write) and can be neither promoted nor disabled. To have a replica again, set replication up again on an empty server.'));
      var want = j.hostname || '';
      body.appendChild(el('p', 'jj-dtext', want ? 'Type this server’s name (' + want + ') to confirm:' : 'Type this server’s host name to confirm:'));
      var typed = el('input', 'field'); typed.autocomplete = 'off'; typed.spellcheck = false;
      body.appendChild(typed);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Abandon this replica');
      go.type = 'button';
      go.addEventListener('click', function () {
        var v = typed.value.trim();
        if (!v || (want && v !== want)) { msg.textContent = 'Type the server’s name exactly.'; return; }
        go.disabled = true; msg.textContent = '';
        send('POST', MDB + '/abandon', { confirm: v }).then(function (r) {
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'The replica was not abandoned.'); }
          close(); J.toast('Replication is off on this server.');
          load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
      });
      body.appendChild(go);
    });
  }

  function mariaNodeLine(label, n) {
    if (!n || !n.name) { return null; }
    if (!n.agent_answers) { return label + ' (' + name(n.name) + '): its agent does not answer'; }
    var t = n.running ? 'MariaDB running as ' + n.role + (n.read_only ? ', read-only' : '') : 'MariaDB not running';
    if (n.role === 'replica') { t += ', I/O ' + (n.io_running || '–') + ', SQL ' + (n.sql_running || '–'); }
    return label + ' (' + name(n.name) + '): ' + t;
  }

  function drawMariaFailover(j) {
    mFailHost.textContent = '';
    if (!j || j.error && !j.configured) { return; }
    var c = J.card('MariaDB promote', 'Assisted and fenced: a running primary is made read-only first; nothing promotes by itself');
    if (!j.configured) {
      c.appendChild(el('div', 'jj-act-sub', 'No MariaDB pair is set up. Use josjis replication mariadb setup --primary local --replica NAME --primary-addr IP --replica-addr IP.'));
      mFailHost.appendChild(c); return;
    }
    var p = j.pair || {};
    c.appendChild(el('div', 'jj-wptask', name(p.primary) + ' → ' + name(p.replica) + ' (primary at ' + p.primary_addr + ')'));
    if (j.note) { c.appendChild(el('div', 'jj-act-sub', j.note)); mFailHost.appendChild(c); return; }
    var a = j.assessment, ev = j.evidence;
    if (j.error || !a) { c.appendChild(el('div', 'jj-act-sub', j.error || 'Not checked.')); mFailHost.appendChild(c); return; }
    var line = el('div', 'jj-scanlast');
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + (a.verdict === 'healthy' ? 'on' : 'off'), { healthy: 'Healthy', down: 'Primary looks down', suspect: 'Signs disagree', unknown: 'Cannot tell' }[a.verdict] || a.verdict));
    c.appendChild(line);
    c.appendChild(el('div', 'jj-act-sub', a.summary));
    [probeLine(ev.replica_probe), probeLine(ev.panel_probe), mariaNodeLine('The primary’s own agent', ev.primary), mariaNodeLine('The replica', ev.replica)].forEach(function (t) {
      if (t) { c.appendChild(el('div', 'jj-wptask', t)); }
    });
    if (!a.can_promote) { (a.blockers || []).forEach(function (b) { c.appendChild(el('div', 'jj-act-sub', 'Not promotable: ' + b + '.')); }); }
    (a.notes || []).forEach(function (n) { c.appendChild(el('div', 'jj-act-sub', n)); });
    var acts = el('div', 'jj-wptools jj-hooktools');
    var pb = el('button', 'fm-btn fm-danger', a.plan === 'fence' ? 'Switch to the replica…' : 'Promote the replica…');
    pb.type = 'button'; pb.disabled = !a.can_promote;
    pb.addEventListener('click', function () { mariaPromote(a, p); });
    var refresh = el('button', 'fm-btn', 'Check now');
    refresh.type = 'button';
    refresh.addEventListener('click', load);
    acts.appendChild(pb); acts.appendChild(refresh);
    c.appendChild(acts);
    mFailHost.appendChild(c);
  }

  function mariaPromote(a, p) {
    J.modal(a.plan === 'fence' ? 'Switch to the replica?' : 'Promote the replica?', function (body, close) {
      var box = null, typed = null;
      if (a.plan === 'fence') {
        body.appendChild(el('p', 'jj-dtext', 'The primary is made read-only, the replica waits until it has every change, then it becomes the writable primary. No writes are lost, but the sites cannot write until you point them at the new primary.'));
      } else {
        body.appendChild(el('p', 'jj-dtext', 'The primary does not answer. How far behind the replica is cannot be known: the old primary’s last writes may be lost. This cannot be undone without rebuilding the old primary as a replica.'));
        var lab = el('label', 'jj-dtext');
        box = el('input'); box.type = 'checkbox';
        lab.appendChild(box);
        lab.appendChild(document.createTextNode(' I have made sure the old primary is switched off, or cut off from everything that writes to it.'));
        body.appendChild(lab);
        body.appendChild(el('p', 'jj-dtext', 'Type the replica’s server name (' + p.replica + ') to accept that the last writes may be lost:'));
        typed = el('input', 'field'); typed.autocomplete = 'off'; typed.spellcheck = false;
        body.appendChild(typed);
      }
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Promote now');
      go.type = 'button';
      go.addEventListener('click', function () {
        var req = {};
        if (a.plan !== 'fence') {
          if (!box.checked) { msg.textContent = 'Confirm that the old primary is off first.'; return; }
          if (typed.value.trim() !== p.replica) { msg.textContent = 'Type the replica’s server name exactly.'; return; }
          req = { confirm_primary_off: true, confirm_unknown_lag: typed.value.trim() };
        }
        go.disabled = true; msg.textContent = '';
        send('POST', MDB + '/promote', req).then(function (r) {
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'The replica was not promoted.'); }
          close(); J.toast('Promoted.');
          J.modal('The replica is now the primary', function (b2) { b2.appendChild(el('p', 'jj-dtext', (r.data && r.data.next) || 'Point your sites at it.')); });
          load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
      });
      body.appendChild(go);
    });
  }

  function load() {
    J.get('/api/v1/replication').then(drawStatus);
    J.get(MDB).then(drawMariaStatus, function () { drawMariaStatus(null); });
    J.get(MDB + '/failover').then(drawMariaFailover, function () { drawMariaFailover(null); });
    return J.get(FO).then(drawFailover);
  }
  load();
})();
