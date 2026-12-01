(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('list');
  var task = document.getElementById('task');
  var busy = false;

  function size(n) {
    if (n > 1073741824) { return (n / 1073741824).toFixed(1) + ' GB'; }
    if (n > 1048576) { return (n / 1048576).toFixed(1) + ' MB'; }
    return Math.max(1, Math.round(n / 1024)) + ' KB';
  }
  function when(c) { return c.slice(0, 4) + '-' + c.slice(4, 6) + '-' + c.slice(6, 8) + ' ' + c.slice(9, 11) + ':' + c.slice(11, 13); }
  function label(scope) { return scope === 'sites' ? 'All websites' : scope.replace(/^db-/, '').replace('-', ' · '); }

  function panel(title, lines, footer) {
    task.textContent = '';
    var head = J.el('div', 'uuemq1v');
    var box = J.el('div', 'uckcaff');
    box.appendChild(J.el('div', 'u1siyic0', 'BACKUP'));
    box.appendChild(J.el('div', 'd u1rh9y8z', title));
    head.appendChild(box);
    task.appendChild(head);
    var body = J.el('div', 'm u1f4p4bc');
    lines.forEach(function (l) { body.appendChild(J.el('div', 'info', l)); });
    task.appendChild(body);
    if (footer) { task.appendChild(footer); }
  }

  function code(text) { var c = window.prompt(text || 'Enter the current code from your authenticator app:'); return c ? c.trim() : ''; }
  function withCode(c, fn) {
    return J.post('/api/v1/auth/reauth', { code: c }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return fn();
    });
  }
  function waitJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  function load() {
    return J.get('/api/v1/backups').then(function (j) {
      if (!j) { return; }
      list.textContent = '';
      if (j.error) { list.appendChild(J.el('div', 'uz70www empty', j.error === 403 ? 'Only operators and administrators can see backups.' : 'Could not load backups. Is the agent running?')); return; }
      document.getElementById('count').textContent = j.backups.length + (j.backups.length === 1 ? ' backup' : ' backups');
      if (!j.backups.length) { list.appendChild(J.el('div', 'uz70www empty', 'No backups yet.')); }
      j.backups.forEach(function (b) {
        var row = J.el('div', 'u10oi5i5');
        var who = J.el('div', 'udrcskk');
        who.appendChild(J.el('div', 'u1iedg5n', label(b.scope)));
        who.appendChild(J.el('div', 'u5aig9x', when(b.created) + ' UTC'));
        row.appendChild(who);
        row.appendChild(J.el('span', 'm u1fncgnk', size(b.size)));
        row.appendChild(J.el('span', 'ueqye3s', 'Encrypted'));
        var v = J.el('button', 'u1rx2uyq', 'Verify');
        v.type = 'button'; v.disabled = busy;
        v.addEventListener('click', function () { verify(b); });
        var d = J.el('button', 'u1rx2uyq', 'Delete');
        d.type = 'button';
        d.addEventListener('click', function () { del(b); });
        row.appendChild(v); row.appendChild(d);
        list.appendChild(row);
      });
    });
  }

  function verify(b) {
    busy = true;
    panel('Checking ' + label(b.scope), ['Decrypting the whole file to check that it is intact...'], null);
    J.post('/api/v1/backups/' + encodeURIComponent(b.file) + '/verify').then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the check.'); }
      return waitJob(r.data.job);
    }).then(function () { panel('Backup is intact', [b.file, 'Every part decrypted and checked.'], null); })
      .catch(function (e) { panel('Check failed', [e.message], null); })
      .then(function () { busy = false; return load(); });
  }

  function del(b) {
    if (!window.confirm('Delete this backup? ' + b.file)) { return; }
    var c = code();
    if (!c) { return; }
    withCode(c, function () {
      return fetch('/api/v1/backups/' + encodeURIComponent(b.file), {
        method: 'DELETE', credentials: 'same-origin',
        headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete.'); }
      return load();
    }).catch(function (e) { window.alert(e.message); });
  }

  function idle() {
    J.get('/api/v1/databases').then(function (j) {
      var options = [{ value: 'sites', label: 'All websites' }];
      ((j && j.databases) || []).forEach(function (d) { options.push({ value: d.engine + '/' + d.name, label: 'Database ' + d.name + ' (' + d.engine + ')' }); });
      var foot = J.el('div', 'u1cxzyxz backfoot');
      var host = J.el('div', 'backpick');
      foot.appendChild(host);
      var pick = J.select(host, { options: options, value: 'sites', label: 'What to back up' });
      var go = J.el('button', 'ufhhxny', 'Back up now');
      go.type = 'button';
      go.addEventListener('click', function () {
        var v = pick.value().split('/');
        var body = v[0] === 'sites' ? { scope: 'sites' } : { scope: 'database', engine: v[0], name: v[1] };
        go.disabled = true; busy = true;
        panel('Backing up', ['Reading, compressing and encrypting. This can take a while for large sites.'], null);
        J.post('/api/v1/backups', body).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the backup.'); }
          return waitJob(r.data.job);
        }).then(function () { panel('Backup saved', ['It is encrypted. Keep a copy of the recovery key somewhere else.'], null); })
          .catch(function (e) { panel('Backup failed', [e.message], null); })
          .then(function () { busy = false; return load(); }).then(idle);
      });
      foot.appendChild(go);
      var key = J.el('button', 'u17sa425', 'Show recovery key');
      key.type = 'button';
      key.addEventListener('click', function () {
        var c = code('The recovery key decrypts every backup. Enter the current code from your authenticator app:');
        if (!c) { return; }
        withCode(c, function () { return J.post('/api/v1/backups/key'); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not show the key.'); }
          panel('Recovery key', [r.data.key, 'Store it somewhere that is not this server. Without it, backups cannot be read if the server is lost.'], foot);
        }).catch(function (e) { window.alert(e.message); });
      });
      foot.appendChild(key);
      panel('Nothing running', [
        'Backups are compressed and encrypted on this server. Only databases created by the panel are backed up.',
        'To restore on any machine that has the key:',
        'josjis backup-decrypt --key key.txt --in FILE.jjbk --out data',
        'Daily backups: start the panel with --backup-daily 03:00.'
      ], foot);
    });
  }

  idle();
  load();
})();
