// Backups: what has been saved, a way to make one, check one, bring one back, and the key.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('bk');
  if (!box) { return; }
  var MORE_ICON = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
  var all = [], filter = 'all', busy = null;
  var sideHost = null, listHost = null;
  var remote = { configured: false }, schedule = { enabled: false, time: '03:00' };
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  function size(n) {
    if (n > 1073741824) { return (n / 1073741824).toFixed(1) + ' GB'; }
    if (n > 1048576) { return (n / 1048576).toFixed(1) + ' MB'; }
    return Math.max(1, Math.round(n / 1024)) + ' KB';
  }
  function when(c) { return c.slice(0, 4) + '-' + c.slice(4, 6) + '-' + c.slice(6, 8) + ' ' + c.slice(9, 11) + ':' + c.slice(11, 13) + ' UTC'; }
  function typeOf(scope) { return scope === 'sites' ? 'Websites' : scope.indexOf('site-') === 0 ? 'Website' : 'Database'; }
  function labelOf(scope) {
    if (scope === 'sites') { return 'All websites'; }
    if (scope.indexOf('site-') === 0) { return scope.slice(5); }
    return scope.replace(/^db-/, '').replace('-', ' · ');
  }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(j.result || {}); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }
  function working(text) { busy = text; drawSummary(); drawList(); }

  // ---- Actions ---------------------------------------------------------------
  function create(body) {
    if (busy) { return Promise.resolve(); }
    working('Backing up. Reading, compressing and encrypting; this can take a while for large sites.');
    return J.post('/api/v1/backups', body).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the backup.'); }
      return pollJob(r.data.job);
    }).then(function (res) {
      if (remote.configured && remote.enabled && res && res.file) {
        working('Copying the backup to ' + remote.bucket + '.');
        return J.post('/api/v1/backups/' + encodeURIComponent(res.file) + '/upload').then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the copy.'); }
          return pollJob(r.data.job);
        }).then(function () { busy = null; J.toast('Backup saved and copied to ' + remote.bucket + '.'); return load(); }, function (e) {
          busy = null; load();
          J.modal('The backup is saved, but not copied', function (b) { b.appendChild(el('p', 'jj-dtext', e.message)); });
        });
      }
      busy = null; J.toast('Backup saved.'); return load();
    }).catch(function (e) { busy = null; drawSummary(); drawList(); J.modal('The backup failed', function (b) { b.appendChild(el('p', 'jj-dtext', e.message)); }); });
  }

  function verify(b) {
    if (busy) { J.toast('Wait for the task that is running.'); return; }
    working('Checking ' + labelOf(b.scope) + '. Decrypting the whole file to see that it is intact.');
    J.post('/api/v1/backups/' + encodeURIComponent(b.file) + '/verify').then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the check.'); }
      return pollJob(r.data.job);
    }).then(function () { busy = null; drawSummary(); drawList(); J.toast('The backup is intact: every part decrypted and checked.'); })
      .catch(function (e) { busy = null; drawSummary(); drawList(); J.modal('The check failed', function (body) { body.appendChild(el('p', 'jj-dtext', e.message)); }); });
  }

  function upload(b) {
    if (busy) { J.toast('Wait for the task that is running.'); return; }
    working('Copying ' + labelOf(b.scope) + ' to ' + remote.bucket + '.');
    J.post('/api/v1/backups/' + encodeURIComponent(b.file) + '/upload').then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the copy.'); }
      return pollJob(r.data.job);
    }).then(function () { busy = null; J.toast('Copied to ' + remote.bucket + '.'); return load(); })
      .catch(function (e) { busy = null; drawSummary(); drawList(); J.modal('The copy failed', function (body) { body.appendChild(el('p', 'jj-dtext', e.message)); }); });
  }

  function saveSchedule(body, close, msg, go) {
    go.disabled = true; msg.textContent = '';
    return fetch('/api/v1/backups/schedule', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify(body) })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); })
      .then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not save.'); }
        schedule = r.data; close(); J.toast(r.data.enabled ? 'Daily backup at ' + r.data.time + '.' : 'Daily backup is off.'); drawSummary();
      }).catch(function (e) { go.disabled = false; msg.textContent = e.message; });
  }

  function scheduleDialog() {
    J.modal('Daily backup', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Backs up all websites and every database the panel made, once a day, and keeps the seven newest of each kind. A failure sends an alert if notifications are set up.'));
      var onHost = el('div', 'scopes');
      var on = J.select(onHost, { options: [{ value: 'on', label: 'On' }, { value: 'off', label: 'Off' }], value: schedule.enabled ? 'on' : 'off', label: 'Daily backup' });
      var r1 = el('div', 'jj-frow'); r1.appendChild(el('label', 'jj-flabel', 'Daily backup')); r1.appendChild(onHost); body.appendChild(r1);
      var time = el('input', 'field'); time.type = 'time'; time.value = schedule.time || '03:00';
      var r2 = el('div', 'jj-frow'); r2.appendChild(el('label', 'jj-flabel', 'Time (server time)')); r2.appendChild(time); body.appendChild(r2);
      if (remote.configured && remote.enabled) { body.appendChild(el('p', 'jj-fhint', 'Each backup is also copied to ' + remote.bucket + '.')); }
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save'); go.type = 'button';
      go.addEventListener('click', function () { saveSchedule({ enabled: on.value() === 'on', time: time.value || '03:00' }, close, msg, go); });
      body.appendChild(go);
    });
  }

  function remoteDialog() {
    J.modal('Remote storage', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Copies each backup (already encrypted) to S3-compatible storage: Amazon S3, Backblaze B2, Wasabi, Cloudflare R2, MinIO and others. The secret key stays on this server, readable by root only. The provider keeps old copies until you delete them: set a lifecycle rule there.'));
      var f = {};
      function field(key, label, ph, type) {
        var i = el('input', 'field'); i.autocomplete = 'off'; i.spellcheck = false; i.autocapitalize = 'none';
        if (type) { i.type = type; }
        i.placeholder = ph || ''; f[key] = i;
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(i); body.appendChild(r);
        return i;
      }
      field('endpoint', 'Address', 'https://s3.eu-central-1.amazonaws.com').value = remote.endpoint || '';
      field('region', 'Region', 'eu-central-1').value = remote.region || '';
      field('bucket', 'Bucket', 'my-backups').value = remote.bucket || '';
      field('prefix', 'Folder (optional)', 'josjis/server1').value = remote.prefix || '';
      field('access_key', 'Access key', '').value = remote.access_key || '';
      field('secret_key', 'Secret key', remote.configured ? 'Unchanged' : '', 'password');
      var auto = el('label', 'jj-wpcheck'); var ai = document.createElement('input'); ai.type = 'checkbox'; ai.checked = remote.configured ? !!remote.enabled : true;
      auto.appendChild(ai); auto.appendChild(el('span', '', 'Copy every new backup automatically'));
      var path = el('label', 'jj-wpcheck'); var pi = document.createElement('input'); pi.type = 'checkbox'; pi.checked = !!remote.path_style;
      path.appendChild(pi); path.appendChild(el('span', '', 'Put the bucket in the path (MinIO and some others need this)'));
      body.appendChild(auto); body.appendChild(path);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var acts = el('div', 'jj-dbrow');
      var save = el('button', 'fm-btn fm-primary jj-addgo', 'Save'); save.type = 'button';
      acts.appendChild(save);
      if (remote.configured) {
        var test = el('button', 'fm-btn jj-addgo', 'Test'); test.type = 'button'; acts.appendChild(test);
        var rm = el('button', 'fm-btn jj-addgo fm-danger', 'Remove'); rm.type = 'button'; acts.appendChild(rm);
        test.addEventListener('click', function () {
          test.disabled = true; msg.textContent = 'Testing…';
          J.post('/api/v1/backups/remote/test').then(function (r) {
            if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the test.'); }
            return pollJob(r.data.job);
          }).then(function () { msg.textContent = 'It works: a small file was written and deleted.'; test.disabled = false; })
            .catch(function (e) { msg.textContent = e.message; test.disabled = false; });
        });
        rm.addEventListener('click', function () {
          J.ask({ title: 'Disconnect the remote storage?', text: 'Backups stop being copied there. The ones already stored are kept.', confirm: 'Disconnect', danger: true }).then(function (ok) {
            if (!ok) { return; }
            rm.disabled = true;
            return J.confirm2FA().then(function () {
            return J.withCode(function () {
              return fetch('/api/v1/backups/remote', { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' } })
                .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
            });
          }).then(function (r) {
            if (r.status !== 200) { throw new Error(r.data.error || 'Could not remove.'); }
            remote = { configured: false }; close(); J.toast('Remote storage removed.'); load();
          }).catch(function (e) { rm.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
          });
        });
      }
      body.appendChild(acts);
      save.addEventListener('click', function () {
        save.disabled = true; msg.textContent = '';
        var payload = { endpoint: f.endpoint.value.trim(), region: f.region.value.trim(), bucket: f.bucket.value.trim(), prefix: f.prefix.value.trim(),
          access_key: f.access_key.value.trim(), secret_key: f.secret_key.value, path_style: pi.checked, enabled: ai.checked };
        J.confirm2FA().then(function () {
          return J.withCode(function () {
            return fetch('/api/v1/backups/remote', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify(payload) })
              .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
          });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not save.'); }
          remote = r.data; close(); J.toast('Remote storage saved. Use Test to check it.'); drawSummary(); drawList();
        }).catch(function (e) { save.disabled = false; if (e.message !== 'Cancelled.') { msg.textContent = e.message; } });
      });
    });
  }

  function remove(b) {
    J.modal('Delete this backup?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', labelOf(b.scope) + ' from ' + when(b.created) + ' is deleted for good. It cannot be brought back.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Delete backup');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.confirm2FA().then(function () {
          return J.withCode(function () {
            return fetch('/api/v1/backups/' + encodeURIComponent(b.file), {
              method: 'DELETE', credentials: 'same-origin',
              headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
            }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
          });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete.'); }
          close(); J.toast('Deleted.'); return load();
        }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }

  function restore(b) {
    var site = b.scope.slice(5);
    J.modal('Restore ' + site + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The files of ' + site + ' are replaced by this backup from ' + when(b.created) + '. The current files are kept aside, never deleted.'));
      var go = el('button', 'fm-btn jj-addgo fm-primary', 'Restore');
      go.type = 'button';
      go.addEventListener('click', function () {
        close();
        if (busy) { return; }
        J.confirm2FA().then(function () {
          working('Restoring ' + site + '.');
          return J.withCode(function () { return J.post('/api/v1/backups/' + encodeURIComponent(b.file) + '/restore', {}); });
        }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the restore.'); }
          return pollJob(r.data.job);
        }).then(function (res) {
          busy = null; drawSummary(); drawList();
          J.modal('Restored', function (body2) {
            body2.appendChild(el('p', 'jj-dtext', site + ' is back as it was in the backup.'));
            if (res.previous_files_kept_at) { body2.appendChild(el('p', 'jj-dtext', 'The previous files are kept in /var/www/' + res.previous_files_kept_at + '.')); }
          });
        }).catch(function (e) { busy = null; drawSummary(); drawList(); fail(e); });
      });
      body.appendChild(go);
    });
  }

  function showKey(btn) {
    btn.disabled = true;
    J.confirm2FA().then(function () {
      return J.withCode(function () { return J.post('/api/v1/backups/key'); });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not show the key.'); }
      J.modal('Recovery key', function (body) {
        body.appendChild(el('p', 'jj-dtext', 'This key decrypts every backup. Store it somewhere that is not this server: without it, backups cannot be read if the server is lost.'));
        var row = el('div', 'jj-vrow jj-keyrow');
        row.appendChild(el('span', 'jj-vvalue secret', r.data.key));
        var c = el('button', 'fm-btn fm-small jj-vcopy', 'Copy');
        c.type = 'button';
        c.addEventListener('click', function () {
          if (navigator.clipboard && navigator.clipboard.writeText) {
            navigator.clipboard.writeText(r.data.key).then(function () { c.textContent = 'Copied'; setTimeout(function () { c.textContent = 'Copy'; }, 1500); }, function () {});
          }
        });
        row.appendChild(c);
        body.appendChild(row);
      });
    }).catch(fail).then(function () { btn.disabled = false; });
  }

  function createDialog() {
    Promise.all([J.get('/api/v1/databases'), J.get('/api/v1/sites')]).then(function (a) {
      var options = [{ value: 'sites', label: 'All websites' }];
      ((a[1] && a[1].sites) || []).filter(function (s) { return s.kind === 'static' || s.kind === 'php' || s.kind === 'app'; })
        .forEach(function (s) { options.push({ value: 'site/' + s.domain, label: 'Website ' + s.domain }); });
      ((a[0] && a[0].databases) || []).forEach(function (d) { options.push({ value: 'db/' + d.engine + '/' + d.name, label: 'Database ' + d.name + ' (' + d.engine + ')' }); });
      J.modal('Back up now', function (body, close) {
        body.appendChild(el('p', 'jj-dtext', 'The backup is compressed and encrypted on this server. Databases made by the panel can be backed up one by one.'));
        var r = el('div', 'jj-frow');
        r.appendChild(el('label', 'jj-flabel', 'What to back up'));
        var host = el('div', 'scopes');
        r.appendChild(host);
        body.appendChild(r);
        var pick = J.select(host, { options: options, value: 'sites', label: 'What to back up' });
        var go = el('button', 'fm-btn fm-primary jj-addgo', 'Back up');
        go.type = 'button';
        go.addEventListener('click', function () {
          var v = pick.value().split('/');
          var payload = v[0] === 'sites' ? { scope: 'sites' } : v[0] === 'site' ? { scope: 'site', name: v.slice(1).join('/') } : { scope: 'database', engine: v[1], name: v[2] };
          close(); create(payload);
        });
        body.appendChild(go);
      });
    });
  }

  function restoreHelp() {
    J.modal('Restore on another machine', function (body) {
      body.appendChild(el('p', 'jj-dtext', 'Any machine that has the recovery key can read a backup, even if this server is gone:'));
      body.appendChild(el('pre', 'jj-logbox', 'josjis backup-decrypt --key key.txt --in FILE.jjbk --out data'));
      body.appendChild(el('p', 'jj-dtext', 'Daily backups and the remote copy are set on this page. The seven newest of each kind are kept on this server.'));
    });
  }

  // ---- Page ------------------------------------------------------------------
  // The tiles across the top: make one, how many there are, how big, and the key.
  function drawSummary() {
    sideHost.textContent = '';
    var total = all.reduce(function (n, b) { return n + b.size; }, 0);
    // The whole tile is the button: it is the one thing to do on this page.
    var now = el('button', 'jj-tile jj-t-lime jj-tilecta');
    now.type = 'button'; now.disabled = !!busy;
    now.addEventListener('click', createDialog);
    now.appendChild(el('div', 'jj-tl', 'Back up'));
    now.appendChild(el('div', 'd jj-tn jj-tnhead', busy ? 'Working…' : 'Back up now'));
    var icon = el('span', 'jj-ctaicon');
    icon.innerHTML = '<svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.8" stroke-linecap="round" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg>';
    now.appendChild(icon);
    now.appendChild(el('div', 'jj-ts', busy || 'Encrypted on this server. Keep a copy of the recovery key somewhere else.'));
    sideHost.appendChild(now);
    sideHost.appendChild(J.tile('orange', 'Backups', all.length, (all.length ? size(total) + ' · latest ' + when(all[0].created) : 'None yet')));
    var auto = J.tile('yellow', 'Automatic', schedule.enabled ? 'Daily ' + schedule.time : 'Off',
      remote.configured ? 'Copied to ' + remote.bucket + (remote.enabled ? '' : ' by hand only') : 'Only on this server');
    var ab = el('div', 'jj-tilebtns');
    var sb = el('button', 'jj-tilebtn', 'Schedule'); sb.type = 'button'; sb.addEventListener('click', scheduleDialog);
    var rb = el('button', 'jj-tilebtn', 'Remote storage'); rb.type = 'button'; rb.addEventListener('click', remoteDialog);
    ab.appendChild(sb); ab.appendChild(rb);
    auto.insertBefore(ab, auto.querySelector('.jj-ts'));
    sideHost.appendChild(auto);
    var more = J.tile('dark', 'Recovery', null, 'The key decrypts every backup, even on another machine.');
    var mb = el('div', 'jj-tilebtns');
    var key = el('button', 'jj-tilebtn', 'Recovery key');
    key.type = 'button'; key.addEventListener('click', function () { showKey(key); });
    var how = el('button', 'jj-tilebtn link', 'How to restore');
    how.type = 'button'; how.addEventListener('click', restoreHelp);
    mb.appendChild(key); mb.appendChild(how);
    more.insertBefore(mb, more.querySelector('.jj-ts'));
    sideHost.appendChild(more);
  }

  function row(b) {
    var r = el('div', 'jj-bkrow');
    var name = el('div', 'jj-compname2');
    name.appendChild(el('strong', '', labelOf(b.scope)));
    name.appendChild(el('small', '', when(b.created)));
    r.appendChild(name);
    r.appendChild(el('span', 'jj-wpchip', typeOf(b.scope)));
    r.appendChild(el('span', 'jj-bksize', size(b.size)));
    var st = el('span', 'jj-dstate jj-dstate-on', b.remote ? 'Encrypted · copied' : 'Encrypted');
    var sc = el('div', 'jj-compstatus'); sc.appendChild(st);
    r.appendChild(sc);
    var acts = el('div', 'jj-compacts');
    var v = el('button', 'fm-btn fm-small', 'Verify');
    v.type = 'button'; v.disabled = !!busy;
    v.addEventListener('click', function () { verify(b); });
    acts.appendChild(v);
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn');
    more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + labelOf(b.scope)); more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = MORE_ICON;
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      var items = [];
      if (b.scope.indexOf('site-') === 0) { items.push({ label: 'Restore…', run: function () { restore(b); } }); items.push(null); }
      if (remote.configured) { items.push({ label: b.remote ? 'Copy again to ' + remote.bucket : 'Copy to ' + remote.bucket, run: function () { upload(b); } }); items.push(null); }
      items.push({ label: 'Delete…', danger: true, run: function () { remove(b); } });
      J.menu(wrap, items);
    });
    wrap.appendChild(more);
    acts.appendChild(wrap);
    r.appendChild(acts);
    return r;
  }

  function drawList() {
    var items = all.filter(function (b) {
      return filter === 'all' || (filter === 'sites' ? b.scope.indexOf('db-') !== 0 : b.scope.indexOf('db-') === 0);
    });
    listHost._jjFirst = Math.min(listHost._jjFirst || 0, Math.max(0, items.length - 1));
    listHost.textContent = '';
    if (!items.length) {
      if (listHost._jjPager) { listHost._jjPager.hidden = true; }
      listHost.appendChild(el('div', 'jj-empty', all.length ? 'No backups of that kind.' : 'No backups yet. Use “Back up now” to make the first one.'));
      return;
    }
    J.paginate(listHost, items, row, { size: 10 });
  }

  function build() {
    box.textContent = '';
    sideHost = el('div', 'jj-tiles4');
    box.appendChild(sideHost);
    // The filter sits above the table, not inside it.
    var bar = el('div', 'jj-permbar jj-bkbar');
    var tabs = el('div', 'jj-permfilters');
    [['all', 'All'], ['sites', 'Websites'], ['db', 'Databases']].forEach(function (f) {
      var b = el('button', 'jj-permfilter' + (f[0] === filter ? ' on' : ''), f[1]);
      b.type = 'button';
      b.addEventListener('click', function () {
        filter = f[0];
        Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); });
        listHost._jjFirst = 0; drawList();
      });
      tabs.appendChild(b);
    });
    bar.appendChild(tabs);
    box.appendChild(bar);
    var card = el('section', 'jj-card jj-complist');
    var hd = el('div', 'jj-bkrow jj-thead');
    ['Backup', 'Type', 'Size', 'Status', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
    card.appendChild(hd);
    listHost = el('div', 'jj-complistbody');
    card.appendChild(listHost);
    box.appendChild(card);
    drawSummary(); drawList();
  }

  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '16px'); return d; }
    box.textContent = '';
    var tiles = el('div', 'jj-tiles4');
    tiles.appendChild(J.tile('lime', 'Back up', null, ''));
    tiles.appendChild(J.tile('orange', 'Backups', '–', ''));
    tiles.appendChild(J.tile('yellow', 'Automatic', '–', ''));
    tiles.appendChild(J.tile('dark', 'Recovery', null, ''));
    box.appendChild(tiles);
    var card = el('section', 'jj-card jj-complist');
    for (var i = 0; i < 3; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('45%')); r.appendChild(line('16%')); card.appendChild(r); }
    box.appendChild(card);
  }

  function load() {
    return Promise.all([J.get('/api/v1/backups'), J.get('/api/v1/backups/remote'), J.get('/api/v1/backups/schedule')]).then(function (a) {
      var j = a[0];
      if (!j) { return; }
      if (a[1] && !a[1].error) { remote = a[1]; }
      if (a[2] && !a[2].error) { schedule = a[2]; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only operators and administrators can see backups.' : 'Could not load backups. Is the agent running?')); return; }
      all = (j.backups || []).slice();
      if (!listHost || !listHost.isConnected) { build(); } else { drawSummary(); drawList(); }
    });
  }

  skeleton();
  load();
})();
