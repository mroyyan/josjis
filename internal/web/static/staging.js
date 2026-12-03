// The Staging tab of a website (static, PHP and app sites): make a copy to try
// changes on, push the copy back to the live site (files, chosen environment
// variables, the database), and undo the last push. WordPress sites have their
// own copy and push on the WordPress tab.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/staging$/.exec(window.location.pathname);
  var box = document.getElementById('staging');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var plan = null;

  function ago(ts) {
    var s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
    if (s < 90) { return 'a minute ago'; }
    if (s < 3600) { return Math.round(s / 60) + ' minutes ago'; }
    if (s < 86400) { return Math.round(s / 3600) + ' hours ago'; }
    var d = Math.round(s / 86400);
    return d + (d === 1 ? ' day ago' : ' days ago');
  }

  // A task of the panel: poll until it ends. Resolves with the whole task, which carries the
  // password of a new copy the first time it is read.
  function poll(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(j); } else { reject(new Error((j && j.error) || 'It did not finish.')); }
        });
      })();
    });
  }
  function start(path, payload, busy, working) {
    return J.confirm2FA().then(function () {
      working(busy);
      return J.withCode(function () { return J.post(path, payload); });
    }).then(function (r) {
      if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'It could not be started.'); }
      return poll(r.data.job);
    });
  }
  function row(body, label, node, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    body.appendChild(r);
    return r;
  }
  function check(body, label, on) {
    var l = el('label', 'jj-wpcheck');
    var c = el('input'); c.type = 'checkbox'; c.checked = !!on;
    l.appendChild(c); l.appendChild(document.createTextNode(' ' + label));
    body.appendChild(l);
    return c;
  }

  // ---- make a copy --------------------------------------------------------------
  var DB_GUESS = {
    url: ['DATABASE_URL', 'DB_URL', 'DATABASE_DSN', 'SQLALCHEMY_DATABASE_URI'],
    name: ['DB_NAME', 'DB_DATABASE', 'DATABASE_NAME', 'PGDATABASE', 'MYSQL_DATABASE'],
    user: ['DB_USER', 'DB_USERNAME', 'DATABASE_USER', 'PGUSER', 'MYSQL_USER'],
    password: ['DB_PASSWORD', 'DB_PASS', 'DATABASE_PASSWORD', 'PGPASSWORD', 'MYSQL_PASSWORD']
  };

  function copyDialog() {
    J.get('/api/v1/databases').then(function (dbs) {
      var list = (dbs && dbs.databases) || [];
      J.modal('Make a staging copy of ' + site, function (body, close) {
        body.appendChild(el('p', 'jj-dtext', 'A new website with a copy of the files and the environment of ' + site + (plan.kind === 'static' ? '' : ', and one database if you choose it') + '. Scheduled tasks and processes are copied switched off, outgoing mail is blocked, search engines are told to stay away, and the copy is protected by a password that is shown once. ' + site + ' is only read.'));
        var target = el('input', 'field'); target.placeholder = 'staging.' + site; target.autocomplete = 'off'; target.spellcheck = false;
        row(body, 'Domain of the copy', target, 'Point its DNS here, or turn off the protection; the copy needs its own address.');
        var dbSel = null, dbHost = null, mapRows = {};
        var vars = plan.vars || [];
        var names = vars.map(function (v) { return v.name; });
        if (plan.kind !== 'static') {
          dbSel = el('select', 'field');
          var none = el('option', '', 'No database'); none.value = ''; dbSel.appendChild(none);
          // Staging copies SQL databases only; a MongoDB database is not offered.
          list.filter(function (d) { return d.engine !== 'mongodb'; }).forEach(function (d) { var o = el('option', '', d.name + ' (' + (d.engine === 'mariadb' ? 'MariaDB' : 'PostgreSQL') + ')'); o.value = d.engine + '/' + d.name; dbSel.appendChild(o); });
          row(body, 'Database to copy', dbSel, 'It is copied into a new database with its own user and password. Only tables and data are copied.');
          dbHost = el('div', 'jj-stagedb'); dbHost.hidden = true;
          dbHost.appendChild(el('p', 'jj-fhint', 'Which variables hold the connection? They are pointed at the copy; nothing is guessed. At least one is needed.'));
          [['url', 'Address (DATABASE_URL)'], ['name', 'Database name'], ['user', 'Database user'], ['password', 'Password']].forEach(function (k) {
            var sel = el('select', 'field');
            var o0 = el('option', '', 'Not used'); o0.value = ''; sel.appendChild(o0);
            names.forEach(function (n) { var o = el('option', '', n); o.value = n; sel.appendChild(o); });
            var guess = DB_GUESS[k[0]].filter(function (n) { return names.indexOf(n) >= 0; })[0];
            if (guess) { sel.value = guess; }
            mapRows[k[0]] = sel;
            row(dbHost, k[1], sel);
          });
          body.appendChild(dbHost);
          dbSel.addEventListener('change', function () { dbHost.hidden = !dbSel.value; });
        }
        var live = {}, repl = {};
        if (vars.length) {
          body.appendChild(el('div', 'jj-flabel jj-stagehead', 'Environment'));
          body.appendChild(el('p', 'jj-fhint', 'Every variable is copied. Tick “live only” for a key the copy must not have (payments, mail), and type a replacement if it needs a value of its own.'));
          var tbl = el('div', 'jj-stagevars');
          vars.forEach(function (v) {
            var r = el('div', 'jj-stagevar');
            var nm = el('span', 'jj-stagename');
            nm.appendChild(el('strong', '', v.name));
            if (v.has_domain) { nm.appendChild(el('small', 'jj-stagewarn', 'mentions ' + site)); }
            r.appendChild(nm);
            var lo = el('label', 'jj-stagelo'); var c = el('input'); c.type = 'checkbox'; live[v.name] = c;
            lo.appendChild(c); lo.appendChild(document.createTextNode(' live only'));
            r.appendChild(lo);
            var rp = el('input', 'field jj-stagerep'); rp.placeholder = 'replacement (optional)'; rp.autocomplete = 'off'; rp.spellcheck = false; repl[v.name] = rp;
            rp.setAttribute('aria-label', 'Replacement for ' + v.name);
            r.appendChild(rp);
            tbl.appendChild(r);
          });
          body.appendChild(tbl);
        }
        var prot = check(body, 'Protect the copy with a password (recommended)', true);
        var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
        var go = el('button', 'fm-btn fm-primary jj-addgo', 'Make the copy'); go.type = 'button';
        go.addEventListener('click', function () {
          var t = target.value.trim().toLowerCase();
          if (!t) { msg.textContent = 'Give the domain of the copy.'; return; }
          var req = { target: t, unprotected: !prot.checked, live_only: [], replace: {} };
          vars.forEach(function (v) {
            if (live[v.name].checked) { req.live_only.push(v.name); }
            if (repl[v.name].value !== '') { req.replace[v.name] = repl[v.name].value; }
          });
          if (dbSel && dbSel.value) {
            var p = dbSel.value.split('/');
            req.database = { engine: p[0], name: p[1] };
            req.db_vars = {};
            Object.keys(mapRows).forEach(function (k) { if (mapRows[k].value) { req.db_vars[k] = mapRows[k].value; } });
            if (!Object.keys(req.db_vars).length) { msg.textContent = 'Choose the variable that holds the database connection.'; return; }
          }
          go.disabled = true; msg.textContent = '';
          start(base + '/stage', req, 'Copying…', function (t2) { go.textContent = t2; }).then(function (j) {
            close();
            var sec = j.secret, res = j.result || {};
            J.toast('The copy ' + t + ' is ready.');
            if (sec && sec.password) {
              J.reveal('Password of ' + t, 'Anyone who opens ' + t + ' is asked for this user and password. Copy it now: it is not shown again. You can set another on the copy’s Access page.', 'User: ' + sec.user + '\nPassword: ' + sec.password);
            }
            if (res.started === false) { J.toast('The copy was made but its app did not start; check its logs.', true); }
            load();
          }).catch(function (e) { go.disabled = false; go.textContent = 'Make the copy'; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
        });
        body.appendChild(go);
        setTimeout(function () { target.focus(); }, 0);
      });
    });
  }

  // ---- push ---------------------------------------------------------------------
  function pushDialog() {
    var live = plan.live;
    J.modal('Push to ' + live, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Puts what you choose from this staging site on ' + live + '. An encrypted backup of ' + live + ' is taken first and kept for at least a week; ' + (plan.kind === 'static' ? '' : live + ' shows a short maintenance page while the database or the files are swapped; ') + 'if anything fails, ' + live + ' is put back as it was. This staging site is only read.'));
      var files = check(body, plan.kind === 'app' ? 'The release running here (the same one that was tested is promoted; nothing is rebuilt)' : 'The files', true);
      var keep = null;
      if (plan.kind === 'php') {
        keep = el('input', 'field'); keep.placeholder = 'uploads storage'; keep.autocomplete = 'off'; keep.spellcheck = false;
        row(body, 'Keep these paths of ' + live, keep, 'Folders or files of public/ that stay as they are on ' + live + ' (uploads, a storage folder), separated by spaces. Everything else is replaced.');
      }
      var vars = (plan.vars || []).filter(function (v) { return v.in_staging; });
      var ticks = {};
      if (plan.kind !== 'static') {
        body.appendChild(el('div', 'jj-flabel jj-stagehead', 'Environment variables to push'));
        body.appendChild(el('p', 'jj-fhint', 'Only the ones you tick are written to ' + live + '. The others there stay. Live-only variables and the staging database’s connection are never pushed.'));
        var tbl = el('div', 'jj-stagevars');
        vars.forEach(function (v) {
          var r = el('label', 'jj-stagevar jj-stagepick');
          var c = el('input'); c.type = 'checkbox'; c.disabled = !!v.locked || v.status === 'same'; ticks[v.name] = c;
          r.appendChild(c);
          var nm = el('span', 'jj-stagename'); nm.appendChild(el('strong', '', v.name));
          r.appendChild(nm);
          var why = v.locked === 'live-only' ? 'live only: never pushed' : v.locked === 'database' ? 'staging database: never pushed' : v.status === 'same' ? 'same on both' : v.status === 'new' ? 'new' : 'differs';
          r.appendChild(el('span', 'jj-stagestate jj-stagestate-' + (v.locked ? 'lock' : v.status === 'changed' || v.status === 'new' ? 'diff' : 'same'), why));
          tbl.appendChild(r);
        });
        if (!vars.length) { tbl.appendChild(el('p', 'jj-fhint', 'This site has no environment variables.')); }
        body.appendChild(tbl);
      }
      var db = null, schema = null, schemaToken = '';
      if (plan.database) {
        db = el('select', 'field');
        [['', 'Leave the database of ' + live + ' as it is'],
          ['schema', 'Schema only: add new tables, columns and indexes; keep the rows of ' + live],
          ['replace', 'Replace everything: ' + plan.database.live + ' becomes a copy of ' + plan.database.staging]].forEach(function (o) {
          var opt = el('option', '', o[1]); opt.value = o[0]; db.appendChild(opt);
        });
        row(body, 'Database', db);
        var dbHint = el('p', 'jj-fhint', '');
        body.appendChild(dbHint);
        schema = el('div', 'jj-stageschema'); schema.hidden = true;
        body.appendChild(schema);
        var showSchema = function () {
          schemaToken = '';
          schema.textContent = '';
          schema.appendChild(el('p', 'jj-fhint', 'Comparing the two databases…'));
          // Read directly, so the agent's reason for a refusal (no database pair, a view) is shown.
          fetch(base + '/push/schema', { credentials: 'same-origin' }).then(function (r) {
            return r.json().catch(function () { return {}; }).then(function (j) { return r.ok ? j : { error: (j && j.error) || 'The databases could not be compared.' }; });
          }, function () { return { error: 'The panel could not be reached.' }; }).then(function (sp) {
            schema.textContent = '';
            if (db.value !== 'schema') { return; }
            if (!sp || sp.error) { schema.appendChild(el('p', 'jj-dmsg', (sp && typeof sp.error === 'string' && sp.error) || 'The databases could not be compared.')); return; }
            if (sp.refused && sp.refused.length) {
              schema.appendChild(el('p', 'jj-dtext jj-stagewarn', 'A schema-only push is refused, because it would have to drop or change something on ' + live + ':'));
              var ul = el('ul', 'jj-stagelist');
              sp.refused.forEach(function (r) { ul.appendChild(el('li', '', r)); });
              schema.appendChild(ul);
              schema.appendChild(el('p', 'jj-fhint', 'Make those changes on ' + live + ' by hand (or with the app’s own migrations), or use “Replace everything”.'));
              return;
            }
            if (!sp.changes || !sp.changes.length) { schema.appendChild(el('p', 'jj-fhint', 'The structure is the same on both: there is nothing to add.')); return; }
            schema.appendChild(el('p', 'jj-dtext', (sp.changes.length === 1 ? 'One change' : sp.changes.length + ' changes') + ' will be made on ' + sp.live_db + ':'));
            var list = el('ul', 'jj-stagelist');
            sp.changes.forEach(function (c) { list.appendChild(el('li', '', 'new ' + c.kind + ' ' + c.table + (c.name ? '.' + c.name : ''))); });
            schema.appendChild(list);
            var det = el('details', 'jj-stagesql');
            det.appendChild(el('summary', '', 'The statements that will run'));
            det.appendChild(el('pre', '', sp.sql));
            schema.appendChild(det);
            schemaToken = sp.token || '';
          });
        };
        var syncDB = function () {
          dbHint.textContent = db.value === 'replace'
            ? 'Everything written on ' + live + ' since the copy was made (orders, comments, accounts) is replaced. A backup is taken first and can be restored with “Undo the last push”.'
            : db.value === 'schema'
              ? 'Only what the copy’s structure adds is applied; nothing is dropped or changed, and the rows of ' + live + ' stay. Anything else that differs refuses the push. A backup is taken first.'
              : '';
          schema.hidden = db.value !== 'schema';
          if (db.value === 'schema') { showSchema(); } else { schemaToken = ''; }
        };
        db.addEventListener('change', syncDB); syncDB();
      }
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Back up and push'); go.type = 'button';
      go.addEventListener('click', function () {
        var req = { files: files.checked, keep: keep ? keep.value.trim().split(/\s+/).filter(Boolean) : [], env: [], database: db ? db.value : '' };
        if (req.database === 'schema') {
          if (!schemaToken) { msg.textContent = 'There is no schema change that can be pushed; see the list above.'; return; }
          req.schema_token = schemaToken;
        }
        Object.keys(ticks).forEach(function (n) { if (ticks[n].checked) { req.env.push(n); } });
        if (!req.files && !req.env.length && !req.database) { msg.textContent = 'Choose what to push.'; return; }
        var what = [req.files ? (plan.kind === 'app' ? 'the release' : 'the files') : '', req.env.length ? req.env.length + ' variable' + (req.env.length === 1 ? '' : 's') : '', req.database === 'replace' ? 'the database' : req.database === 'schema' ? 'the new database structure' : ''].filter(Boolean).join(', ');
        J.ask({ title: 'Replace parts of ' + live + '?', text: 'Pushes ' + what + ' to ' + live + '. A backup is taken first; if a step fails, ' + live + ' is put back as it was.', confirm: 'Back up and push', danger: true, type: live }).then(function (ok) {
          if (!ok) { throw new Error('Cancelled.'); }
          go.disabled = true; msg.textContent = '';
          return start(base + '/push', req, 'Backing up ' + live + ' and pushing…', function (t) { go.textContent = t; });
        }).then(function (j) {
          close();
          var res = j.result || {};
          var kept = [res.backup_files, res.backup_database].filter(Boolean).join(' and ');
          J.toast(live + ' is updated.' + (kept ? ' Backup kept: ' + kept + '.' : ''));
          if (res.processes_not_restarted && res.processes_not_restarted.length) { J.toast('Some processes did not restart: ' + res.processes_not_restarted.join(', ') + '.', true); }
          load();
        }).catch(function (e) { go.disabled = false; go.textContent = 'Back up and push'; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  // ---- undo ---------------------------------------------------------------------
  function undoDialog() {
    var lp = plan.last_push;
    J.modal('Undo the last push to ' + site, function (body, close) {
      var staging = lp.staging;
      body.appendChild(el('p', 'jj-dtext', 'The last push came from ' + staging + ' ' + ago(lp.at) + ' and changed ' + [lp.files ? (plan.kind === 'app' ? 'the release' : 'the files') : '', lp.env ? 'the environment' : '', lp.database ? (lp.db_mode === 'schema' ? 'the structure of the database' : 'the database') : ''].filter(Boolean).join(', ') + '.'));
      var mode = el('select', 'field');
      var o1 = el('option', '', 'Code and environment only (the database stays as it is)'); o1.value = 'code'; mode.appendChild(o1);
      if (lp.database) { var o2 = el('option', '', 'Code, environment and database (restore the backup)'); o2.value = 'db'; mode.appendChild(o2); }
      row(body, 'What to put back', mode);
      var warn = el('p', 'jj-fhint', '');
      body.appendChild(warn);
      function sync() {
        warn.textContent = mode.value === 'db'
          ? 'The database goes back to how it was ' + ago(lp.at) + ' (the backup taken before the push). Everything written to ' + site + ' since then is lost; what is there now is saved in a backup first. It needs a fresh authenticator code and typing the site’s name.'
          : 'Fast, and no data is lost: the previous files or release and the previous environment variables come back.';
      }
      mode.addEventListener('change', sync); sync();
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Undo the push'); go.type = 'button';
      go.addEventListener('click', function () {
        var withDB = mode.value === 'db';
        var chain = withDB
          ? J.ask({ title: 'Restore the database of ' + site + '?', text: 'The backup is ' + ago(lp.at) + ' old. Data written since is lost.', confirm: 'Restore the database', danger: true, type: site })
          : Promise.resolve(true);
        chain.then(function (ok) {
          if (!ok) { throw new Error('Cancelled.'); }
          go.disabled = true; msg.textContent = '';
          return start(base + '/push/undo', { database: withDB, confirm: withDB ? site : '' }, 'Undoing…', function (t) { go.textContent = t; });
        }).then(function () {
          close(); J.toast('The last push is undone.'); load();
        }).catch(function (e) { go.disabled = false; go.textContent = 'Undo the push'; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  // ---- page ---------------------------------------------------------------------
  function btn(label, cls, fn) {
    var b = el('button', cls, label); b.type = 'button'; b.addEventListener('click', fn); return b;
  }

  function lastPushCard() {
    var lp = plan.last_push;
    if (!lp || lp.undone) { return null; }
    var c = J.card('Last push', ago(lp.at));
    var what = [lp.files ? (plan.kind === 'app' ? 'release' : 'files') : '', lp.env ? 'environment' : '', lp.database ? (lp.db_mode === 'schema' ? 'database structure' : 'database') : ''].filter(Boolean).join(', ');
    c.appendChild(el('p', 'jj-dtext', 'From ' + lp.staging + ': ' + what + '.' + (lp.database ? ' The backup of the database taken before the push is ' + ago(lp.at) + ' old and is kept for at least a week.' : '')));
    c.appendChild(btn('Undo the last push…', 'fm-btn', undoDialog));
    return c;
  }

  function drawLive() {
    var c = J.card('Staging copies', (plan.copies || []).length ? (plan.copies.length + (plan.copies.length === 1 ? ' copy' : ' copies')) : '');
    c.appendChild(el('p', 'jj-dtext', 'Try a change on a copy of this site first: files, environment' + (plan.kind === 'static' ? '' : ' and a database') + '. When it works, push it back from the copy’s own Staging page. Nothing is changed on ' + site + ' until you push.'));
    (plan.copies || []).forEach(function (cp) {
      var r = el('div', 'jj-taskrow');
      var nm = el('div', 'jj-compname2');
      nm.appendChild(el('strong', '', cp.domain));
      nm.appendChild(el('small', '', cp.database ? 'with a database' : 'files and environment'));
      r.appendChild(nm);
      var a = el('a', 'fm-btn fm-small', 'Open the copy’s Staging page'); a.href = '/sites/' + encodeURIComponent(cp.domain) + '/staging';
      var acts = el('div', 'jj-compacts'); acts.appendChild(a); r.appendChild(acts);
      c.appendChild(r);
    });
    if (plan.maintenance) {
      c.appendChild(el('p', 'jj-dtext jj-stagewarn', site + ' is in maintenance mode, which an interrupted push can leave. Check the site and its “pre-push” backups; “Undo the last push” switches it off again.'));
    }
    c.appendChild(btn('Make a staging copy…', 'fm-btn fm-primary', copyDialog));
    box.appendChild(c);
    var lc = lastPushCard();
    if (lc) { box.appendChild(lc); }
  }

  function drawStaging() {
    var live = plan.live;
    var c = J.card('Push to ' + live, 'staging copy');
    c.appendChild(el('p', 'jj-dtext', 'This site is the staging copy of ' + live + '. Pushing puts the files' + (plan.kind === 'static' ? '' : ', chosen environment variables and the database') + ' you choose on ' + live + ', after an encrypted backup of it. This site is only read.'));
    if (plan.live_maintenance) { c.appendChild(el('p', 'jj-dtext jj-stagewarn', live + ' is in maintenance mode; a push is refused until that is cleared on its Staging page.')); }
    c.appendChild(btn('Push to ' + live + '…', 'fm-btn fm-primary', pushDialog));
    c.appendChild(document.createTextNode(' '));
    var a = el('a', 'fm-btn', 'Open ' + live + ' (undo, history)'); a.href = '/sites/' + encodeURIComponent(live) + '/staging';
    c.appendChild(a);
    box.appendChild(c);
    if (plan.database) {
      var d = J.card('Database', plan.database.engine === 'mariadb' ? 'MariaDB' : 'PostgreSQL');
      d.appendChild(el('p', 'jj-dtext', 'This copy uses ' + plan.database.staging + '; ' + live + ' uses ' + plan.database.live + '. “Schema only” adds the new tables, columns and indexes of this one to the live database and keeps its rows (it refuses anything that would drop or change); “Replace everything” makes the live database an exact copy of this one.'));
      box.appendChild(d);
    }
  }

  function draw() {
    box.textContent = '';
    if (!plan.eligible) {
      var c = J.card('Staging is not available here');
      c.appendChild(el('p', 'jj-dtext', plan.isolated ? 'This site is isolated; bring it back first.' : 'A ' + plan.kind + ' site owns no files or data of its own, so it has no staging.'));
      box.appendChild(c);
      return;
    }
    if (plan.role === 'staging') { drawStaging(); } else { drawLive(); }
  }

  function load() {
    J.get(base + '/stage/plan').then(function (p) {
      if (!p || p.error) {
        box.textContent = '';
        var c = J.card('Staging');
        c.appendChild(el('p', 'jj-dtext', (p && p.error) || 'The staging page could not be loaded.'));
        box.appendChild(c);
        return;
      }
      plan = p;
      draw();
    });
  }
  load();
})();
