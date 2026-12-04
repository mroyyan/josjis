// "Release mode" on the Deployments page of a PHP site (docs/php-deploy-design.md,
// phases 1 and 2): a new or empty PHP site can take builds from CI and Git deploys
// into read-only releases, with its data in data/. A PHP site in the old layout
// gets a short explanation and, when it is empty, the button that turns it on.
// Phase 2: prepared releases, one command of the preset's fixed list run on one
// (a migration names the database to back up first), the switch and discard.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/deployments$/.exec(window.location.pathname);
  var col = document.querySelector('.u18p3o6');
  if (!m || !col) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  var host = el('div', 'jj-releases');
  host.id = 'releases-mode';

  var PRESETS = [['laravel', 'Laravel'], ['front-controller', 'Front controller (Symfony and most frameworks)'], ['plain', 'Plain PHP']];

  function send(body) {
    return J.withCode(function () {
      return fetch(base + '/releases', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: JSON.stringify(body)
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }

  function linesOf(text) {
    return text.split(/[\n,]/).map(function (s) { return s.trim(); }).filter(function (s) { return s !== ''; });
  }

  // The settings dialog: turning release mode on (preset, web folder) or, once
  // on, the persistent paths and the health path.
  function settings(info) {
    var on = info.releases, live = !!info.release;
    J.modal(on ? 'Release settings' : 'Use releases for ' + site, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The code of this site will come only from deploys: a build from CI (an artifact key) or a Git branch with vendor/ committed. ' +
        'Each release is read-only. What the site writes lives in data/ and is linked into every release. Nothing from a build runs as part of a deploy: no composer, no npm, no migrations. ' +
        'A framework command from a fixed list (migrations, caches) can be run as a separate step, by an administrator with a code.'));
      var preset = el('select', 'field'); preset.setAttribute('aria-label', 'Preset');
      PRESETS.forEach(function (p) { var o = el('option', '', p[1]); o.value = p[0]; preset.appendChild(o); });
      preset.value = info.preset || 'plain';
      preset.disabled = live;
      var web = el('select', 'field'); web.setAttribute('aria-label', 'Web folder');
      [['public', 'public/ of each release (recommended)'], ['', 'The release itself (everything in it can be requested, except dotfiles)']].forEach(function (p) {
        var o = el('option', '', p[1]); o.value = p[0]; web.appendChild(o);
      });
      web.value = on ? (info.web_dir || '') : (info.preset === 'plain' ? '' : 'public');
      web.disabled = live;
      function sync() {
        var d = info.presets[preset.value] || {};
        if (preset.value === 'laravel') { web.value = 'public'; web.disabled = true; } else { web.disabled = live; }
        own.textContent = 'Linked from data/ for this preset: ' + ((d.links || []).join(', ') || 'nothing') +
          '. Kept writable in each release: ' + ((d.writable || []).join(', ') || 'nothing') + '.' + ((d.needs || []).length ? ' A release must hold ' + d.needs.join(', ') + '.' : '');
      }
      body.appendChild(el('label', 'jj-flabel', 'Preset')); body.appendChild(preset);
      body.appendChild(el('label', 'jj-flabel', 'Web folder')); body.appendChild(web);
      var own = el('p', 'jj-dtext');
      body.appendChild(own);
      var extras = el('textarea', 'field'); extras.rows = 3; extras.setAttribute('aria-label', 'More persistent paths');
      extras.placeholder = 'More persistent paths, one per line (at most ' + info.max_extra_links + '), for example public/uploads';
      var mine = (info.links || []).filter(function (l) { var d = (info.presets[info.preset] || {}).links || []; return d.indexOf(l) < 0; });
      extras.value = on ? mine.join('\n') : '';
      body.appendChild(el('label', 'jj-flabel', 'More persistent paths')); body.appendChild(extras);
      var health = el('input', 'field'); health.placeholder = 'Health check path, for example /up (default /)'; health.value = info.health_path || ''; health.setAttribute('aria-label', 'Health check path');
      body.appendChild(el('label', 'jj-flabel', 'Health check path')); body.appendChild(health);
      body.appendChild(el('p', 'jj-dtext', 'After each switch the panel asks the site for this path through the web server. A 500 or no answer puts the previous release back. A password, an address rule or a redirect answers before your code, so the check passes but says it did not reach it.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      preset.addEventListener('change', sync); sync();
      var go = el('button', 'fm-btn fm-primary jj-addgo', on ? 'Save' : 'Use releases'); go.type = 'button';
      go.addEventListener('click', function () {
        var req = { enabled: true, links: linesOf(extras.value), health_path: health.value.trim() };
        if (!live) { req.preset = preset.value; req.web_dir = web.value; }
        go.disabled = true; msg.textContent = '';
        send(req).then(function (r) {
          go.disabled = false;
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
          close();
          if (r.data.warning) { J.toast(r.data.warning); }
          window.location.reload();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
      if (on && !live) {
        var off = el('button', 'fm-btn', 'Turn release mode off'); off.type = 'button';
        off.addEventListener('click', function () {
          send({ enabled: false }).then(function (r) {
            if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not turn it off.'); }
            close(); window.location.reload();
          }).catch(function (e) { msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
        });
        body.appendChild(off);
      }
    });
  }

  function draw(info) {
    host.textContent = '';
    var c = J.card('Release mode', info.releases ? 'Code comes from deploys' : 'Off');
    if (!info.releases) {
      document.body.classList.add('jj-php-norel');
      c.appendChild(J.more('Off. This site\'s code is changed with SFTP or the file manager. Turn on release mode to get it from Git or a CI build instead, with a rollback.', [
        'In release mode the code comes only from deploys (a build from CI or a Git branch with vendor/ committed). Each release is read-only, the previous one is kept for rollback, and what the site writes lives in data/.',
        'Release mode is for new or empty sites; staging, previews, site sync, moving to another server, WordPress tools and one-click installs are not available for it yet.'
      ], 'How release mode works'));
      if (info.can_enable) {
        var b = el('button', 'fm-btn fm-primary', 'Use releases'); b.type = 'button';
        b.addEventListener('click', function () { settings(info); });
        c.appendChild(b);
      } else {
        c.appendChild(el('p', 'jj-act-sub', 'It cannot be turned on for this site: ' + info.why_not + '.'));
      }
      host.appendChild(c);
      return;
    }
    var dl = el('dl', 'jj-dl');
    function row(k, v) { dl.appendChild(el('dt', '', k)); dl.appendChild(el('dd', '', v)); }
    var p = info.presets[info.preset] || {};
    row('Preset', (PRESETS.filter(function (x) { return x[0] === info.preset; })[0] || [0, info.preset])[1]);
    row('Web folder', info.web_dir ? info.web_dir + '/ of the live release' : 'the release itself');
    row('Linked from data/', (info.links || []).join(', ') || 'nothing');
    row('Writable in each release', (p.writable || []).join(', ') || 'nothing');
    row('Health check', info.health_path || '/');
    row('Live release', info.release || 'none yet (the placeholder page answers)');
    c.appendChild(dl);
    c.appendChild(J.more('Migrations do not run by themselves: prepare the release, run its migration (after a backup), then switch.', [
      'Nothing from a build runs as part of a deploy. With deploy-on-push, a pushed release goes live with no command and runs on the old schema until someone runs the migration. A rollback puts code back, never the database.',
      'Write .env (Laravel) or .env.local (Symfony) in data/ with the file manager; SFTP accounts land in data/ too. A build must leave out .git and the persistent paths (tar --exclude=./storage --exclude=./.env).'
    ], 'Migrations and files'));
    var b2 = el('button', 'fm-btn', 'Change settings'); b2.type = 'button';
    b2.addEventListener('click', function () { settings(info); });
    c.appendChild(b2);
    host.appendChild(c);
    host.appendChild(prepared);
    drawPrepared(info);
    prepareOption();
    // The Builds from CI card offers "Prepare" for a site in release mode.
    window.JJReleaseMode = info;
    window.dispatchEvent(new Event('jj-release-mode'));
  }

  // ---- phase 2: prepared releases, release commands and the switch

  var prepared = el('div', 'jj-releases-prepared');

  function call(method, path, body) {
    return J.withCode(function () {
      return fetch(base + path, {
        method: method, credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: body ? JSON.stringify(body) : undefined
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }

  function poll(id, done) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { poll(id, done); }, 2000); return; }
      done(j || {});
    });
  }

  function when(ts) { return ts ? new Date(ts * 1000).toLocaleString() : ''; }

  // A checkbox on the Deploy from Git form: download and prepare, do not switch.
  function prepareOption() {
    var go = document.getElementById('go');
    if (!go || document.getElementById('prepare-only')) { return; }
    var lab = el('label', 'jj-prepare-opt');
    var box = el('input'); box.type = 'checkbox'; box.id = 'prepare-only';
    lab.appendChild(box);
    lab.appendChild(document.createTextNode(' Prepare only (not live: run its commands, then switch)'));
    go.parentNode.insertBefore(lab, go);
  }

  function drawPrepared(info) {
    prepared.textContent = '';
    var c = J.card('Prepared releases', 'Not live yet: run their commands, then switch');
    c.appendChild(J.more('A deploy or build can stop before the switch ("Prepare"). It waits up to ' + info.prepared_hours + ' hours (at most ' + info.max_prepared + ' at once).', [
      'The release is checked, made read-only and linked to data/. Nothing from it runs until you run a command from the list below or switch to it. Switching asks the new release through PHP-FPM first (a 500 switches nothing), then checks the site over HTTP and puts the previous release back if it fails.'
    ], 'How a prepared release works'));
    if (info.commands && info.commands.length) {
      c.appendChild(J.more('Commands run as the site, in a sandbox, for at most ' + Math.round(info.command_seconds / 60) + ' minutes.', [
        'They share data/ (storage, .env) with the live release: a cache command clears shared caches too, and a migration changes the database the live site is using. A rollback of the code never rolls back the database; the backup taken before a migration is the way back.'
      ], 'About commands'));
    } else {
      c.appendChild(el('p', 'jj-act-sub', 'This preset has no commands (plain PHP): prepare and switch only.'));
    }
    var list = el('div', 'jj-prepared-list');
    c.appendChild(list);
    if (info.release && info.commands && info.commands.length) {
      var lb = el('button', 'fm-btn', 'Run a command on the live release'); lb.type = 'button';
      lb.addEventListener('click', function () { runDialog(info, info.release, true); });
      c.appendChild(lb);
    }
    prepared.appendChild(c);
    J.get(base + '/deployments').then(function (j) {
      var rows = ((j && j.releases) || []).filter(function (r) { return r.prepared; });
      if (!rows.length) { list.appendChild(el('div', 'jj-act-sub', 'No prepared release. Use "Prepare" on a build from CI, or tick "Prepare only" when you deploy from Git.')); return; }
      rows.forEach(function (r) {
        var row = el('div', 'jj-wptask');
        var src = r.ref ? r.ref + (r.commit ? ' @ ' + r.commit.slice(0, 7) : '') : r.artifact ? 'build ' + r.artifact.slice(0, 12) : '';
        var ran = (r.commands || []).map(function (x) { return x.id + ' (exit ' + x.exit + ')'; }).join(', ');
        row.appendChild(el('div', 'jj-act-sub', r.id + (src ? ' · ' + src : '') + ' · ' + (r.expired ? 'expired' : 'until ' + when(r.prepared_until)) + (ran ? ' · ran ' + ran : '')));
        var acts = el('div', 'jj-wptools');
        if (!r.expired) {
          if (info.commands && info.commands.length) {
            var rb = el('button', 'fm-btn', 'Run a command'); rb.type = 'button';
            rb.addEventListener('click', function () { runDialog(info, r.id, false); });
            acts.appendChild(rb);
          }
          var sb = el('button', 'fm-btn fm-primary', 'Switch'); sb.type = 'button';
          sb.addEventListener('click', function () { switchTo(r); });
          acts.appendChild(sb);
        }
        var db = el('button', 'fm-btn', 'Discard'); db.type = 'button';
        db.addEventListener('click', function () { discard(r); });
        acts.appendChild(db);
        row.appendChild(acts);
        list.appendChild(row);
      });
    }).catch(fail);
  }

  function switchTo(r) {
    J.ask({
      title: 'Switch to ' + r.id + '?',
      text: 'The release is asked through PHP-FPM first; then the web server serves it, the page cache is emptied, the site\'s processes restart on it, and the site is checked over HTTP. If the check fails, the previous release is put back and this one stays prepared.',
      details: (r.commands || []).length ? ['Commands run on it: ' + r.commands.map(function (x) { return x.id + ' (exit ' + x.exit + ')'; }).join(', ')] : ['No command was run on it.'],
      confirm: 'Switch'
    }).then(function (yes) {
      if (!yes) { return; }
      return call('POST', '/releases/' + r.id + '/switch').then(function (x) {
        if (x.status !== 202) { throw new Error((x.data && x.data.error) || 'Could not start.'); }
        J.toast('Switching…');
        poll(x.data.job, function (j) {
          if (j.state === 'ok') { J.toast('Release ' + r.id + ' is live.'); window.location.reload(); } else { J.toast(j.error || 'The switch failed.', true); drawPrepared(window.JJReleaseMode); }
        });
      });
    }).catch(fail);
  }

  function discard(r) {
    J.ask({ title: 'Discard ' + r.id + '?', text: 'The prepared release is deleted. The live site is not touched. A migration that ran on it is not undone.', confirm: 'Discard', danger: true }).then(function (yes) {
      if (!yes) { return; }
      return call('DELETE', '/releases/' + r.id).then(function (x) {
        if (x.status !== 200) { throw new Error((x.data && x.data.error) || 'Could not discard.'); }
        if (x.data.warning) { J.toast(x.data.warning); }
        drawPrepared(window.JJReleaseMode);
      });
    }).catch(fail);
  }

  // One command from the preset's fixed list; a migration names the database
  // the site uses, which is backed up first.
  function runDialog(info, id, live) {
    J.modal('Run a command on ' + id + (live ? ' (live)' : ''), function (body) {
      var pick = el('select', 'field'); pick.setAttribute('aria-label', 'Command');
      info.commands.forEach(function (c) { var o = el('option', '', c.runs); o.value = c.id; pick.appendChild(o); });
      body.appendChild(el('label', 'jj-flabel', 'Command')); body.appendChild(pick);
      var dbBox = el('div', '');
      var dbPick = el('select', 'field'); dbPick.setAttribute('aria-label', 'Database to back up');
      dbBox.appendChild(el('label', 'jj-flabel', 'Database the site uses (backed up first)'));
      dbBox.appendChild(dbPick);
      dbBox.appendChild(el('p', 'jj-dtext', 'The migration runs only after an encrypted backup of this database succeeded; the backup is kept at least a week. ' +
        'It must be a database the panel made and the one your .env names. A rollback of the code never rolls back the database: this backup is the way back (Backups, restore). ' +
        'Prefer migrations both versions of the code can run on.'));
      body.appendChild(dbBox);
      J.get('/api/v1/databases').then(function (j) {
        ((j && j.databases) || []).filter(function (d) { return d.engine === 'mariadb' || d.engine === 'postgresql'; }).forEach(function (d) {
          var o = el('option', '', d.engine + ': ' + d.name); o.value = d.engine + ':' + d.name; dbPick.appendChild(o);
        });
        if (!dbPick.options.length) { var o = el('option', '', 'No MariaDB or PostgreSQL database made by the panel'); o.value = ''; dbPick.appendChild(o); }
      });
      function sync() {
        var c = info.commands.filter(function (x) { return x.id === pick.value; })[0] || {};
        dbBox.hidden = !c.migration;
      }
      pick.addEventListener('change', sync); sync();
      body.appendChild(el('p', 'jj-dtext', live
        ? 'This runs on the live release: what it writes (bootstrap/cache, var/cache, data/) takes effect at once.'
        : 'This release is not live. It shares data/ (storage, .env) and the database with the live site.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var out = el('pre', 'jj-runout'); out.hidden = true; body.appendChild(out);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Run'); go.type = 'button';
      go.addEventListener('click', function () {
        var c = info.commands.filter(function (x) { return x.id === pick.value; })[0];
        if (!c) { return; }
        var req = { command: c.id };
        if (live) { req.live = true; }
        if (c.migration) {
          var v = dbPick.value.split(':');
          if (v.length !== 2) { msg.textContent = 'Choose the database the site uses.'; return; }
          req.backup_database = { engine: v[0], name: v[1] };
        }
        go.disabled = true; msg.textContent = ''; out.hidden = true;
        call('POST', '/releases/' + id + '/run', req).then(function (x) {
          if (x.status !== 202) { throw new Error((x.data && x.data.error) || 'Could not start.'); }
          msg.textContent = c.migration ? 'Backing up, then running ' + c.runs + '…' : 'Running ' + c.runs + '…';
          poll(x.data.job, function (j) {
            go.disabled = false;
            var res = j.result || {};
            msg.textContent = j.state === 'ok' ? 'Done: exit code 0.' : (j.error || 'The command failed.');
            var text = (res.backup ? 'Backup taken first: ' + res.backup + '\n' : '') + (res.output || '(no output)') + (res.note ? '\n\nNote: ' + res.note : '');
            out.textContent = text; out.hidden = false;
            drawPrepared(window.JJReleaseMode);
          });
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  fetch('/api/v1/sites', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (j) {
    var s = j && (j.sites || []).filter(function (x) { return x.domain === site; })[0];
    if (!s || s.kind !== 'php') { return; }
    // Left column, under the Deploy card, so the right one keeps the lists.
    var left = document.querySelector('.jj-colL');
    if (left) { left.appendChild(host); } else { col.insertBefore(host, col.firstChild); }
    return J.get(base + '/releases').then(function (info) {
      if (!info || info.error) { host.textContent = ''; return; }
      draw(info);
    });
  }).catch(fail);
})();
