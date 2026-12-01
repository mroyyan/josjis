(function () {
  'use strict';
  var J = window.JJ;
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/protect$/) || [])[1] || '');
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  var list = document.getElementById('list');
  var task = document.getElementById('task');
  document.getElementById('site').textContent = site;
  var current = null, picks = {}, applied = null;

  var OPTIONS = {
    isolation: {
      title: 'PHP isolation',
      help: 'Shared pool: light, one PHP-FPM for all sites, each site as its own user. Private service: this site gets its own PHP service that cannot see any other site, at the cost of some memory.',
      options: [{ value: 'pool', label: 'Shared pool (light)' }, { value: 'service', label: 'Private service (strongest)' }]
    },
    exec: {
      title: 'Shell commands from PHP',
      help: 'Blocked: exec, system, shell_exec and similar do not work, which stops most webshells. Allow only if a plugin of yours truly needs them.',
      options: [{ value: 'blocked', label: 'Blocked (recommended)' }, { value: 'allowed', label: 'Allowed' }]
    },
    code: {
      title: 'WordPress code',
      help: 'Writable: WordPress can install and update plugins itself. Read-only: the code belongs to root and the site can only write uploads and caches, so a hacked plugin cannot rewrite code or plant a webshell next to it. Updates then go through JosJis.',
      options: [{ value: 'writable', label: 'Writable (WordPress manages itself)' }, { value: 'readonly', label: 'Read-only (safer)' }]
    },
    cron: {
      title: 'WordPress scheduled tasks',
      help: 'On page loads: WordPress checks for due tasks whenever someone visits, so they run late on quiet sites and slow a visitor down on busy ones. System timer: a systemd timer runs them every 5 minutes as the site user, inside the same limits as its PHP. Needs the PHP command line from Components.',
      options: [{ value: 'pageload', label: 'On page loads (default)' }, { value: 'timer', label: 'System timer every 5 minutes' }]
    },
    egress: {
      title: 'Outgoing network',
      help: 'Block mail: the site cannot send email directly, which stops it being used for spam. Web and DNS only: it can reach nothing else. Needs nftables from Components.',
      options: [{ value: 'smtp', label: 'Block outgoing mail' }, { value: 'strict', label: 'Web and DNS only' }, { value: 'off', label: 'No limits' }]
    }
  };

  function panel(title, lines, footer) {
    task.textContent = '';
    var head = J.el('div', 'uuemq1v');
    var box = J.el('div', 'uckcaff');
    box.appendChild(J.el('div', 'u1siyic0', 'PROTECTION'));
    box.appendChild(J.el('div', 'd u1rh9y8z', title));
    head.appendChild(box);
    task.appendChild(head);
    var body = J.el('div', 'm u1f4p4bc');
    lines.forEach(function (l) { body.appendChild(J.el('div', 'info', l)); });
    task.appendChild(body);
    if (footer) { task.appendChild(footer); }
  }

  function row(key, value) {
    var o = OPTIONS[key];
    var r = J.el('div', 'u10oi5i5 protrow');
    var who = J.el('div', 'udrcskk');
    who.appendChild(J.el('div', 'u1iedg5n', o.title));
    r.appendChild(who);
    var host = J.el('div', 'protpick');
    r.appendChild(host);
    picks[key] = J.select(host, { options: o.options, value: value, label: o.title });
    r.addEventListener('mouseenter', function () { panel(o.title, [o.help], foot()); });
    return r;
  }

  function foot() {
    var f = J.el('form', 'u1cxzyxz');
    f.appendChild(J.el('span', 'uc0ikkh', 'Enter the current code from your authenticator app to apply.'));
    var input = J.el('input', 'codein');
    input.inputMode = 'numeric'; input.autocomplete = 'one-time-code'; input.maxLength = 8; input.placeholder = '000000';
    input.setAttribute('aria-label', 'Authenticator code');
    var go = J.el('button', 'ufhhxny', 'Apply');
    go.type = 'submit';
    f.appendChild(input); f.appendChild(go);
    f.addEventListener('submit', function (e) {
      e.preventDefault();
      go.disabled = true;
      J.post('/api/v1/auth/reauth', { code: input.value.trim() }).then(function (r) {
        if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
        return J.post(base + '/options', {
          isolation: picks.isolation ? picks.isolation.value() : '',
          allow_exec: picks.exec ? picks.exec.value() === 'allowed' : false,
          egress: picks.egress ? picks.egress.value() : ''
        });
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not apply the changes.'); }
        applied = r.data;
        if (picks.code && (picks.code.value() === 'readonly') !== !!(current && current.readonly_code)) {
          return J.post(base + '/codemode', { mode: picks.code.value() });
        }
        return { status: 200, data: {} };
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'The code mode could not be changed.'); }
        if (picks.cron && (picks.cron.value() === 'timer') !== !!(current && current.wpcron)) {
          return J.post(base + '/wpcron', { enabled: picks.cron.value() === 'timer' });
        }
        return { status: 200, data: {} };
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'The scheduled tasks could not be changed.'); }
        panel('Applied', ['The site now uses these settings.', applied && applied.egress_enforced === false ? 'The network limit is saved but not enforced yet: install nftables from Components.' : ''], null);
        return load();
      }).catch(function (e) { panel('Not applied', [e.message], foot()); });
    });
    return f;
  }

  function withCode(c, fn) {
    return J.post('/api/v1/auth/reauth', { code: c }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return fn();
    });
  }
  function ask(t) { var c = window.prompt(t || 'Enter the current code from your authenticator app:'); return c ? c.trim() : ''; }
  function waitJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(j.result || {}); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }
  // Run a background task, with a code first when it changes something.
  function run(title, path, body, needCode, render) {
    var go = function () { return J.post(path, body || {}); };
    var start = needCode ? (function () { var c = ask(); if (!c) { return null; } return withCode(c, go); })() : go();
    if (!start) { return; }
    panel(title, ['Working...'], null);
    start.then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
      return waitJob(r.data.job);
    }).then(function (res) { panel(title, render ? render(res) : ['Done.'], null); load(); })
      .catch(function (e) { panel(title, [e.message], null); });
  }
  function sync(title, path, needCode, render) {
    var go = function () { return J.post(path); };
    var p = needCode ? (function () { var c = ask(); return c ? withCode(c, go) : null; })() : go();
    if (!p) { return; }
    p.then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
      panel(title, render ? render(r.data) : ['Done.'], null);
      return load();
    }).catch(function (e) { panel(title, [e.message], null); });
  }
  function list3(label, arr) {
    return arr && arr.length ? [label + ' (' + arr.length + '):'].concat(arr.slice(0, 25).map(function (f) { return '  ' + f.path + (f.why ? ' \u2014 ' + f.why : f.rule ? ' \u2014 ' + f.rule : ''); })) : [];
  }

  function actionRow(title, sub, label, fn) {
    var r = J.el('div', 'u10oi5i5 protrow');
    var who = J.el('div', 'udrcskk');
    who.appendChild(J.el('div', 'u1iedg5n', title));
    who.appendChild(J.el('div', 'u5aig9x', sub));
    r.appendChild(who);
    var b = J.el('button', 'u1rx2uyq', label);
    b.type = 'button';
    b.addEventListener('click', fn);
    r.appendChild(b);
    return r;
  }

  function actions(s) {
    var rows = [];
    if (s.kind === 'php') {
      rows.push(actionRow('Site files', 'Browse, edit and upload files in this site', 'Open', function () {
        window.location.href = '/sites/' + encodeURIComponent(site) + '/files';
      }));
      rows.push(actionRow('Check WordPress files', 'Compares core files with the official checksums', 'Check', function () {
        run('WordPress files', base + '/wordpress/verify', {}, false, function (r) {
          var out = [r.clean ? 'Everything matches WordPress ' + r.version + '.' : 'Problems found in WordPress ' + r.version + ':'];
          return out.concat(list3('Changed', r.modified), list3('Missing', r.missing), list3('Not part of WordPress', r.unknown), list3('PHP in uploads', r.php_in_uploads));
        });
      }));
      rows.push(actionRow('Scan for malware', 'Built-in scanner, nothing to install', 'Scan', function () {
        run('Malware scan', base + '/scan', { engine: 'builtin' }, false, function (r) {
          return [r.clean ? 'Nothing suspicious in ' + r.scanned + ' files. This is not proof the site is clean.' : 'Suspicious files:'].concat(list3('Found', r.findings));
        });
      }));
      rows.push(actionRow('Scan with ClamAV', 'Only if you installed ClamAV; needs about 1.2 GB free memory', 'Scan', function () {
        run('ClamAV scan', base + '/scan', { engine: 'clamav' }, false, function (r) {
          return [r.clean ? 'ClamAV found nothing.' : 'ClamAV found:'].concat(list3('Found', r.findings));
        });
      }));
      rows.push(actionRow('Check plugins', 'Compares versions with wordpress.org', 'Check', function () {
        run('Plugins', base + '/wordpress/plugins', {}, false, function (r) {
          return (r.plugins || []).map(function (p) { return p.slug + ' ' + (p.version || '?') + ' \u2014 ' + (p.status === 'outdated' ? 'update to ' + p.latest : p.status === 'unlisted' ? 'not on wordpress.org: abandoned, removed or not from the directory' : 'up to date'); });
        });
      }));
      rows.push(actionRow('Update WordPress', 'Downloads, checks and replaces the core code, keeping your content', 'Update', function () {
        if (!window.confirm('Update WordPress core now? Back up first if you have not.')) { return; }
        run('Update', base + '/wordpress/update', {}, true, function (r) { return ['WordPress was updated.', r.note || '']; });
      }));
      rows.push(actionRow('Change keys and database password', 'Signs everyone out, including anyone who stole a login', 'Rotate', function () {
        if (!window.confirm('Change the database password and all WordPress keys? Everyone is signed out. Also change the WordPress admin passwords yourself.')) { return; }
        sync('Rotated', base + '/rotate', true, function () { return ['New database password and keys are in place.', 'Change the WordPress administrator passwords too: this does not touch them.']; });
      }));
    }
    if (s.kind === 'php' || s.kind === 'app') {
      rows.push(actionRow(s.isolated ? 'Bring the site back' : 'Take the site offline', s.isolated ? 'It is offline and cut off from the network' : 'For when it is hacked: stops its code, cuts its network, keeps every file', s.isolated ? 'Bring back' : 'Isolate', function () {
        if (!window.confirm(s.isolated ? 'Bring the site back online?' : 'Take the site offline and cut its network? Nothing is deleted.')) { return; }
        sync(s.isolated ? 'Back online' : 'Isolated', base + (s.isolated ? '/unisolate' : '/isolate'), true, function (r) {
          return [r.isolated ? 'The site is offline and its code cannot reach the network.' : 'The site is back.', r.isolated && r.network_cut === false ? 'The network was not cut because nftables is not installed.' : ''];
        });
      }));
    }
    rows.push(actionRow('Back up this site', 'Encrypted copy of its files', 'Back up', function () {
      run('Backup', '/api/v1/backups', { scope: 'site', name: site }, false, function (r) { return ['Saved ' + (r.file || '') + '.', 'Databases are backed up from the Backups page.']; });
    }));
    rows.push(actionRow('Restore from a backup', 'Current files are kept aside, never deleted', 'Choose', function () {
      J.get('/api/v1/backups').then(function (j) {
        var mine = ((j && j.backups) || []).filter(function (b) { return b.scope === 'site-' + site; });
        if (!mine.length) { panel('Restore', ['There is no backup of this site yet.'], null); return; }
        task.textContent = '';
        panel('Restore', ['Pick the backup to put back. The site\u2019s current files are moved aside first.'], null);
        mine.forEach(function (b) {
          var rb = J.el('button', 'u1rx2uyq restorebtn', b.created.slice(0, 4) + '-' + b.created.slice(4, 6) + '-' + b.created.slice(6, 8) + ' ' + b.created.slice(9, 11) + ':' + b.created.slice(11, 13) + ' UTC');
          rb.type = 'button';
          rb.addEventListener('click', function () {
            if (!window.confirm('Restore this backup? The current files are kept aside.')) { return; }
            run('Restore', '/api/v1/backups/' + encodeURIComponent(b.file) + '/restore', {}, true, function (r) { return ['Restored.', 'The previous files are kept in /var/www/' + (r.previous_files_kept_at || '')]; });
          });
          task.appendChild(rb);
        });
      });
    }));
    return rows;
  }

  function load() {
    return J.get('/api/v1/sites').then(function (j) {
      if (!j) { return; }
      list.textContent = '';
      var s = ((j.sites || []).filter(function (x) { return x.domain === site; }))[0];
      if (!s) { list.appendChild(J.el('div', 'uz70www empty', 'No such website.')); return; }
      current = s;
      document.getElementById('state').textContent = s.kind === 'php' ? 'PHP site' : s.kind === 'app' ? 'App' : 'Static';
      picks = {};
      if (s.kind === 'php') {
        list.appendChild(row('isolation', s.isolation || 'pool'));
        list.appendChild(row('exec', s.allow_exec ? 'allowed' : 'blocked'));
        list.appendChild(row('code', s.readonly_code ? 'readonly' : 'writable'));
        list.appendChild(row('cron', s.wpcron ? 'timer' : 'pageload'));
      }
      if (s.kind === 'php' || s.kind === 'app') { list.appendChild(row('egress', s.egress || 'smtp')); }
      actions(s).forEach(function (r) { list.appendChild(r); });
      if (!Object.keys(picks).length && s.kind === 'static') { list.insertBefore(J.el('div', 'uz70www empty', 'Static sites run no code, so there is nothing to contain.'), list.firstChild); }
      panel('Hover a setting', ['Each setting limits what a hacked site could do to the rest of the server.', 'Nothing here is installed for you; options that need a package say so.'], Object.keys(picks).length ? foot() : null);
    });
  }

  load();
})();
