// Protection of one website: how it is contained, checks that look for
// trouble, backups, and what to do when it has been hacked.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/protect$/.exec(window.location.pathname);
  var box = document.getElementById('prot');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  document.title = 'Josjis · ' + site;
  var X_ICON = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  var OPTIONS = {
    isolation: {
      title: 'PHP isolation',
      help: 'Shared pool is light: one PHP for all sites, each as its own user. A private service gives this site its own PHP that cannot see any other site, for some memory.',
      options: [{ value: 'pool', label: 'Shared pool' }, { value: 'service', label: 'Private service' }]
    },
    exec: {
      title: 'Shell commands from PHP',
      help: 'Blocked stops exec, system and shell_exec, which stops most webshells. Allow only if a plugin of yours truly needs them.',
      options: [{ value: 'blocked', label: 'Blocked' }, { value: 'allowed', label: 'Allowed' }]
    },
    phpver: {
      title: 'PHP version',
      help: 'Each site can run on its own PHP version. Install more versions from Components. WordPress and its plugins decide which versions they support.',
      options: []
    },
    phpmem: {
      title: 'PHP memory per request',
      help: 'The most memory one PHP request may use. Default is sized for this server. Raise it only if a plugin asks for more.',
      options: [{ value: 'default', label: 'Default' }].concat([64, 128, 256, 512, 1024, 2048].map(function (n) { return { value: String(n), label: n + ' MB' }; }))
    },
    phpupload: {
      title: 'Largest upload',
      help: 'The biggest file that can be uploaded to this site, such as media in WordPress. Default is PHP’s own small limit.',
      options: [{ value: 'default', label: 'Default' }].concat([16, 64, 128, 256, 512, 1024].map(function (n) { return { value: String(n), label: n + ' MB' }; }))
    },
    phptime: {
      title: 'Longest request',
      help: 'How long one PHP request may run before it is stopped. Imports and backups plugins may need more.',
      options: [{ value: 'default', label: 'Default' }].concat([30, 60, 120, 300, 600].map(function (n) { return { value: String(n), label: n + ' seconds' }; }))
    },
    code: {
      title: 'WordPress code',
      help: 'Writable lets WordPress install and update plugins itself. Read-only makes the code belong to root, so a hacked plugin cannot rewrite code or plant a webshell; updates then go through Josjis.',
      options: [{ value: 'writable', label: 'Writable' }, { value: 'readonly', label: 'Read-only' }]
    },
    cron: {
      title: 'WordPress scheduled tasks',
      help: 'On page loads, tasks run when someone visits: late on quiet sites, slow on busy ones. A system timer runs them every 5 minutes as the site user. Needs the PHP command line from Components.',
      options: [{ value: 'pageload', label: 'On page loads' }, { value: 'timer', label: 'System timer' }]
    },
    egress: {
      title: 'Outgoing network',
      help: 'Blocking mail stops the site being used for spam. Web and DNS only lets it reach nothing else. Needs nftables from Components.',
      options: [{ value: 'smtp', label: 'Block mail' }, { value: 'strict', label: 'Web and DNS only' }, { value: 'off', label: 'No limits' }]
    }
  };

  var phpVersions = [];
  var current = null, picks = {}, startValues = {}, applyBtn = null, busy = false;

  // ---- Dialogs ----------------------------------------------------------------
  function modal(title, build, cls) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask jj-dbmodal ' + (cls || '');
    var body = el('div');
    body.appendChild(el('h2', 'd jj-dtitle', title));
    var x = el('button', 'jj-dclose');
    x.type = 'button'; x.setAttribute('aria-label', 'Close'); x.innerHTML = X_ICON;
    x.addEventListener('click', function () { dlg.close(); });
    build(body, function () { dlg.close(); });
    dlg.appendChild(x); dlg.appendChild(body);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    document.body.appendChild(dlg);
    dlg.showModal();
  }
  function confirmBox(title, text, label, danger, fn) {
    modal(title, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', text));
      var go = el('button', 'fm-btn jj-addgo ' + (danger ? 'fm-danger' : 'fm-primary'), label);
      go.type = 'button';
      go.addEventListener('click', function () { close(); fn(); });
      body.appendChild(go);
    });
  }
  function showResult(title, lines) {
    modal(title, function (body) {
      var pre = el('pre', 'jj-logbox', lines.filter(Boolean).join('\n') || 'Done.');
      body.appendChild(pre);
    }, 'jj-logmodal');
  }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  // ---- Work -------------------------------------------------------------------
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
  // Marks the button as working while fn runs.
  function working(btn, label, fn) {
    if (busy) { J.toast('Wait for the task that is running.'); return; }
    busy = true;
    var old = btn.textContent;
    btn.disabled = true; btn.textContent = label; btn.classList.add('jj-working');
    var done = function () { busy = false; btn.disabled = false; btn.textContent = old; btn.classList.remove('jj-working'); };
    Promise.resolve().then(fn).then(done, function (e) { done(); fail(e); });
  }
  // A background task. Tasks that change something ask for the code first.
  function runTask(btn, label, title, path, body, needCode, render) {
    working(btn, label, function () {
      return (needCode ? J.confirm2FA() : Promise.resolve()).then(function () {
        return J.withCode(function () { return J.post(path, body || {}); });
      }).then(function (r) {
        if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
        return pollJob(r.data.job);
      }).then(function (res) { showResult(title, render ? render(res) : ['Done.']); return load(); });
    });
  }
  function syncTask(btn, label, title, path, render) {
    working(btn, label, function () {
      return J.confirm2FA().then(function () {
        return J.withCode(function () { return J.post(path, {}); });
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
        showResult(title, render ? render(r.data) : ['Done.']);
        return load();
      });
    });
  }
  function list3(label, arr) {
    return arr && arr.length ? [label + ' (' + arr.length + '):'].concat(arr.slice(0, 25).map(function (f) { return '  ' + f.path + (f.why ? ' — ' + f.why : f.rule ? ' — ' + f.rule : ''); })) : [];
  }

  // ---- Parts of the page ------------------------------------------------------
  function card(title, hint) {
    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', title));
    if (hint) { h.appendChild(el('span', 'jj-card-hint', hint)); }
    c.appendChild(h);
    return c;
  }
  function actRow(title, sub, label, fn, danger) {
    var r = el('div', 'jj-act');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', title));
    t.appendChild(el('div', 'jj-act-sub', sub));
    r.appendChild(t);
    var b = el('button', 'envlink iconbtn' + (danger ? ' jj-danger' : ''), label);
    b.type = 'button';
    b.addEventListener('click', function () { fn(b); });
    r.appendChild(b);
    return r;
  }

  function settingRow(key, value) {
    var o = OPTIONS[key];
    if (/^php(mem|upload|time)$/.test(key) && !o.options.some(function (x) { return x.value === value; })) {
      o.options = o.options.concat([{ value: value, label: value + (key === 'phptime' ? ' seconds' : ' MB') }]);
    }
    if (key === 'phpver') {
      o.options = [{ value: 'default', label: 'Default' }].concat(phpVersions.map(function (v) { return { value: v, label: 'PHP ' + v }; }));
      if (!o.options.some(function (x) { return x.value === value; })) { o.options.push({ value: value, label: 'PHP ' + value + ' (not installed)' }); }
    }
    var r = el('div', 'jj-act jj-protset');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', o.title));
    t.appendChild(el('div', 'jj-act-sub', o.help));
    r.appendChild(t);
    var host = el('div', 'protpick jj-protpick');
    r.appendChild(host);
    picks[key] = J.select(host, { options: o.options, value: value, label: o.title });
    startValues[key] = value;
    host.addEventListener('change', dirty);
    return r;
  }

  function dirty() {
    if (!applyBtn) { return; }
    var changed = Object.keys(picks).some(function (k) { return picks[k].value() !== startValues[k]; });
    applyBtn.disabled = !changed;
    applyBtn.parentNode.classList.toggle('on', changed);
  }

  function limit(pick) { return pick.value() === 'default' ? 0 : parseInt(pick.value(), 10); }

  function apply() {
    working(applyBtn, 'Applying…', function () {
      var applied = null;
      var codeNow = picks.code ? picks.code.value() : null, cronNow = picks.cron ? picks.cron.value() : null;
      return J.confirm2FA().then(function () {
        return J.withCode(function () {
          return J.post(base + '/options', {
            isolation: picks.isolation ? picks.isolation.value() : '',
            allow_exec: picks.exec ? picks.exec.value() === 'allowed' : false,
            egress: picks.egress ? picks.egress.value() : '',
            php_version: picks.phpver ? picks.phpver.value() : '',
            php_memory: picks.phpmem ? limit(picks.phpmem) : undefined,
            php_upload: picks.phpupload ? limit(picks.phpupload) : undefined,
            php_time: picks.phptime ? limit(picks.phptime) : undefined
          });
        });
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not apply the changes.'); }
        applied = r.data;
        if (picks.code && (codeNow === 'readonly') !== !!(current && current.readonly_code)) {
          return J.post(base + '/codemode', { mode: codeNow });
        }
        return { status: 200, data: {} };
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'The code mode could not be changed.'); }
        if (picks.cron && (cronNow === 'timer') !== !!(current && current.wpcron)) {
          return J.post(base + '/wpcron', { enabled: cronNow === 'timer' });
        }
        return { status: 200, data: {} };
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'The scheduled tasks could not be changed.'); }
        J.toast(applied && applied.egress_enforced === false ? 'Saved. The network limit is not enforced until nftables is installed.' : 'The new settings are in place.');
        return load();
      });
    });
  }

  function settingsCard(s) {
    var c = card('Containment', 'Limits what a hacked site could do to the rest of the server');
    picks = {}; startValues = {};
    if (s.kind === 'php') {
      c.appendChild(settingRow('phpver', s.php_version || 'default'));
      c.appendChild(settingRow('phpmem', s.php_memory ? String(s.php_memory) : 'default'));
      c.appendChild(settingRow('phpupload', s.php_upload ? String(s.php_upload) : 'default'));
      c.appendChild(settingRow('phptime', s.php_time ? String(s.php_time) : 'default'));
      c.appendChild(settingRow('isolation', s.isolation || 'pool'));
      c.appendChild(settingRow('exec', s.allow_exec ? 'allowed' : 'blocked'));
      c.appendChild(settingRow('code', s.readonly_code ? 'readonly' : 'writable'));
      c.appendChild(settingRow('cron', s.wpcron ? 'timer' : 'pageload'));
    }
    if (s.kind === 'php' || s.kind === 'app') { c.appendChild(settingRow('egress', s.egress || 'smtp')); }
    if (!Object.keys(picks).length) {
      c.appendChild(el('div', 'jj-empty', 'Static sites run no code, so there is nothing to contain.'));
      return c;
    }
    var bar = el('div', 'jj-applybar');
    bar.appendChild(el('span', 'jj-applyhint', 'Changes apply after you confirm with your authenticator code.'));
    applyBtn = el('button', 'fm-btn fm-primary', 'Apply changes');
    applyBtn.type = 'button'; applyBtn.disabled = true;
    applyBtn.addEventListener('click', apply);
    bar.appendChild(applyBtn);
    c.appendChild(bar);
    return c;
  }

  function checksCard(s) {
    var c = card('Checks', 'Look for trouble. Nothing is changed.');
    c.appendChild(actRow('WordPress files', 'Compares the core files with the official checksums.', 'Check', function (b) {
      runTask(b, 'Checking…', 'WordPress files', base + '/wordpress/verify', {}, false, function (r) {
        var out = [r.clean ? 'Everything matches WordPress ' + r.version + '.' : 'Problems found in WordPress ' + r.version + ':'];
        return out.concat(list3('Changed', r.modified), list3('Missing', r.missing), list3('Not part of WordPress', r.unknown), list3('PHP in uploads', r.php_in_uploads));
      });
    }));
    c.appendChild(actRow('Malware scan', 'The built-in scanner. Nothing to install.', 'Scan', function (b) {
      runTask(b, 'Scanning…', 'Malware scan', base + '/scan', { engine: 'builtin' }, false, function (r) {
        return [r.clean ? 'Nothing suspicious in ' + r.scanned + ' files. This is not proof the site is clean.' : 'Suspicious files:'].concat(list3('Found', r.findings));
      });
    }));
    c.appendChild(actRow('ClamAV scan', 'Only if you installed ClamAV. Needs about 1.2 GB of free memory.', 'Scan', function (b) {
      runTask(b, 'Scanning…', 'ClamAV scan', base + '/scan', { engine: 'clamav' }, false, function (r) {
        return [r.clean ? 'ClamAV found nothing.' : 'ClamAV found:'].concat(list3('Found', r.findings));
      });
    }));
    c.appendChild(actRow('Plugins', 'Compares their versions with wordpress.org.', 'Check', function (b) {
      runTask(b, 'Checking…', 'Plugins', base + '/wordpress/plugins', {}, false, function (r) {
        return (r.plugins || []).map(function (p) { return p.slug + ' ' + (p.version || '?') + ' — ' + (p.status === 'outdated' ? 'update to ' + p.latest : p.status === 'unlisted' ? 'not on wordpress.org: abandoned, removed or not from the directory' : 'up to date'); });
      });
    }));
    return c;
  }

  function when(c) { return c.slice(0, 4) + '-' + c.slice(4, 6) + '-' + c.slice(6, 8) + ' ' + c.slice(9, 11) + ':' + c.slice(11, 13) + ' UTC'; }

  function backupsCard() {
    var c = card('Backups', 'Encrypted copies of the site’s files');
    c.appendChild(actRow('Back up now', 'Databases are backed up from the Backups page.', 'Back up', function (b) {
      runTask(b, 'Backing up…', 'Backup', '/api/v1/backups', { scope: 'site', name: site }, false, function (r) { return ['Saved ' + (r.file || '') + '.']; });
    }));
    c.appendChild(actRow('Restore', 'Pick a backup to put back. The current files are kept aside, never deleted.', 'Choose', function (b) {
      working(b, 'Loading…', function () {
        return J.get('/api/v1/backups').then(function (j) {
          var mine = ((j && j.backups) || []).filter(function (x) { return x.scope === 'site-' + site; });
          modal('Restore ' + site, function (body, close) {
            if (!mine.length) { body.appendChild(el('p', 'jj-dtext', 'There is no backup of this site yet.')); return; }
            body.appendChild(el('p', 'jj-dtext', 'The current files are moved aside first, never deleted.'));
            mine.forEach(function (bk) {
              var r = el('div', 'jj-vrow jj-restorerow');
              r.appendChild(el('span', 'jj-vvalue', when(bk.created)));
              var go = el('button', 'fm-btn fm-small', 'Restore');
              go.type = 'button';
              go.addEventListener('click', function () {
                close();
                confirmBox('Restore this backup?', 'The backup from ' + when(bk.created) + ' replaces the site’s files. The current files are kept aside.', 'Restore', false, function () {
                  runTask(b, 'Restoring…', 'Restore', '/api/v1/backups/' + encodeURIComponent(bk.file) + '/restore', {}, true, function (res) {
                    return ['Restored.', 'The previous files are kept in /var/www/' + (res.previous_files_kept_at || '')];
                  });
                });
              });
              r.appendChild(go);
              body.appendChild(r);
            });
          });
        });
      });
    }));
    return c;
  }

  function emergencyCard(s) {
    var c = card('If the site is hacked');
    if (s.kind === 'php') {
      c.appendChild(actRow('Change keys and database password', 'Signs everyone out, including anyone who stole a login. WordPress admin passwords are not touched: change those too.', 'Rotate', function (b) {
        confirmBox('Change the keys and the database password?', 'Everyone is signed out. Also change the WordPress admin passwords yourself.', 'Rotate', false, function () {
          syncTask(b, 'Rotating…', 'Rotated', base + '/rotate', function () { return ['New database password and keys are in place.', 'Change the WordPress administrator passwords too: this does not touch them.']; });
        });
      }));
    }
    if (s.kind === 'php' || s.kind === 'app') {
      var off = !!s.isolated;
      c.appendChild(actRow(off ? 'Bring the site back' : 'Take the site offline', off ? 'It is offline and cut off from the network.' : 'Stops its code and cuts its network. Every file is kept.', off ? 'Bring back' : 'Isolate', function (b) {
        confirmBox(off ? 'Bring the site back online?' : 'Take the site offline?', off ? 'The site starts serving again.' : 'Its code stops and its network is cut. Nothing is deleted.', off ? 'Bring back' : 'Take offline', !off, function () {
          syncTask(b, off ? 'Bringing back…' : 'Isolating…', off ? 'Back online' : 'Isolated', base + (off ? '/unisolate' : '/isolate'), function (r) {
            return [r.isolated ? 'The site is offline and its code cannot reach the network.' : 'The site is back.', r.isolated && r.network_cut === false ? 'The network was not cut because nftables is not installed.' : ''];
          });
        });
      }, !off));
    }
    if (!c.querySelector('.jj-act')) { c.appendChild(el('div', 'jj-empty', 'Nothing to do here for a static site.')); }
    return c;
  }

  function draw(s) {
    box.textContent = '';
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    left.appendChild(settingsCard(s));
    if (s.kind === 'php') { left.appendChild(checksCard(s)); }
    right.appendChild(backupsCard());
    right.appendChild(emergencyCard(s));
    box.appendChild(left); box.appendChild(right);
    dirty();
  }

  function skeleton() {
    function line(w) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', '16px'); return d; }
    function sk(title, n) {
      var c = card(title);
      for (var i = 0; i < n; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('55%')); r.appendChild(line('20%')); c.appendChild(r); }
      return c;
    }
    box.textContent = '';
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    left.appendChild(sk('Containment', 4)); left.appendChild(sk('Checks', 3));
    right.appendChild(sk('Backups', 2)); right.appendChild(sk('If the site is hacked', 2));
    box.appendChild(left); box.appendChild(right);
  }

  function load() {
    return Promise.all([J.get('/api/v1/sites'), J.get('/api/v1/components')]).then(function (a) {
      var j = a[0];
      if (!j) { return; }
      phpVersions = ((a[1] && a[1].components) || []).filter(function (c) { return /^php\d\.\d$/.test(c.id) && c.installed; })
        .map(function (c) { return c.id.slice(3); }).sort().reverse();
      var s = ((j.sites || []).filter(function (x) { return x.domain === site; }))[0];
      if (!s) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'There is no website called ' + site + '.')); return; }
      current = s;
      draw(s);
    });
  }

  skeleton();
  load();
})();
