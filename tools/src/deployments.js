(function () {
  'use strict';
  var J = window.JJ;

  // "Deploy now" is the main action of this page: it sits first in the row of
  // buttons above the log, not alone on a row of its own under the tabs.
  (function () {
    var open = document.getElementById('deploy-open'), row = document.querySelector('.dkey');
    if (!open || !row) { return; }
    var title = open.parentNode;
    open.textContent = 'Deploy now';
    open.className = 'fm-btn fm-primary';
    row.insertBefore(open, row.firstChild);
    if (title && !title.querySelector('button, a')) { title.hidden = true; }
  })();
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/deployments$/) || [])[1] || '');
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  var log = document.getElementById('log');
  // The first row of the page: what is live, what is kept, how code gets here.
  var tilesHost = J.el('div', 'jj-deploytiles');
  tilesHost.setAttribute('data-jj-page', 'tiles'); // the site frame drops empty rows; this one is filled later
  var grid = document.querySelector('.ul7e0yt');
  if (grid && grid.parentNode) { grid.parentNode.insertBefore(tilesHost, grid); }
  var hookState = null;
  var ciInfo = null;
  window.JJDeploy = { setCI: function (i) { ciInfo = i; if (lastReleases) { drawTiles(lastReleases); } } };
  function drawTiles(j) {
    var rel = (j && j.releases) || [];
    var live = rel.filter(function (r) { return r.live; })[0];
    var kept = rel.filter(function (r) { return !r.live && !r.prepared; }).length;
    tilesHost.textContent = '';
    tilesHost.appendChild(J.tiles([
      { key: 'live', color: 'lime', label: 'Live now', value: live ? live.id : 'None', sub: live ? source(live) : 'The placeholder page answers.' },
      { key: 'kept', color: 'dark', label: 'Releases kept', value: String(kept), sub: kept ? 'You can roll back to them.' : 'Nothing to roll back to yet.' },
      { key: 'ci', color: 'purple', label: 'Builds from CI', value: ciInfo ? (ciInfo.auto && ciInfo.auto.enabled ? 'Auto' : ciInfo.keys ? 'Manual' : 'Not set up') : '…', sub: ciInfo ? (ciInfo.auto && ciInfo.auto.enabled ? 'Branch ' + ciInfo.auto.branch + ' goes live by itself.' : ciInfo.waiting ? ciInfo.waiting + ' build waiting for you.' : ciInfo.keys ? 'Builds wait for your code.' : 'Make a key to start.') : '' },
      { key: 'auto', color: 'yellow', label: 'Git auto-deploy', value: hookState && hookState.enabled ? 'On' : 'Off', sub: hookState && hookState.enabled ? 'On a push to ' + hookState.ref + ' (' + hookState.provider + ').' : 'Deploys only when you press Deploy.' }
    ]));
  }
  function loadHook() { return J.get(base + '/webhook').then(function (st) { hookState = st && !st.error ? st : null; if (lastReleases) { drawTiles(lastReleases); } }); }
  loadHook();
  var lastReleases = null;
  (function () {
    var card = document.querySelector('.u1epn4fs');
    if (!card) { return; }
    var h = J.el('div', 'jj-card-head');
    h.appendChild(J.el('h2', 'd jj-card-title', 'Deploy from Git'));
    card.insertBefore(h, card.firstChild);
    // Two real columns, so a card that grows (the log, a dialog's result) never moves another one across.
    var colL = J.el('div', 'jj-colL');
    card.parentNode.insertBefore(colL, card);
    colL.appendChild(card);
    var live = document.querySelector('.u984eq7');
    if (live) { live.hidden = true; }
  })();

  document.getElementById('site').textContent = site;
  document.getElementById('env-link').href = '/sites/' + encodeURIComponent(site) + '/env';

  // What Deploy from Git can and cannot do, said up front so nobody expects a build.
  (function () {
    var row = document.querySelector('.dkey');
    if (!row || !row.parentNode) { return; }
    var note = J.more('For a repository that already holds the finished files: downloads a branch or tag and switches the site to it. If you build in CI, use Builds from CI instead.', [
      'Works for: static sites (commit the finished files, for example the dist or build folder), Go apps (a compiled program named app), Node.js apps (the entry file, with node_modules committed) and Python apps (the module file). PHP sites work in release mode (Laravel, Symfony, plain PHP; commit vendor/ on a deploy branch, or offer a build from CI): see the Release mode card.',
      'Does not work for: anything that needs npm install, composer install, pip install or go build on the server, or database migrations as part of a deploy (a PHP site in release mode runs its framework\'s migration as a separate step, after a backup: see Prepared releases). If your project needs a build, run it in CI and offer the result to this site as a build (the Builds from CI card).'
    ], 'What works and what does not');
    row.parentNode.insertBefore(note, row);
  })();

  // The output of a deploy or of the app's logs is a terminal in a dialog.
  var out = null; // the log element of the open dialog
  function showTerm(title) {
    var dlg = J.modal(title, function (body) {
      var term = J.el('div', 'jj-term');
      var th = J.el('div', 'jj-term-head');
      th.appendChild(J.el('span', 'jj-term-title', site));
      var clear = J.el('button', 'jj-term-clear', 'Clear'); clear.type = 'button';
      th.appendChild(clear);
      term.appendChild(th);
      out = J.el('div', 'm dlog');
      out.setAttribute('role', 'log'); out.setAttribute('aria-live', 'polite');
      term.appendChild(out);
      clear.addEventListener('click', function () { out.textContent = ''; });
      body.appendChild(term);
    }, 'jj-termdlg');
    dlg.addEventListener('close', function () { out = null; });
    return dlg;
  }
  function line(t) {
    if (!out) { showTerm('Output'); }
    var d = J.el('div', '', new Date().toLocaleTimeString([], { hour12: false }) + '  ' + t);
    out.appendChild(d);
    out.scrollTop = out.scrollHeight;
  }

  function withCode(_c, fn) { return J.withCode(fn); }

  // Where a release came from: the branch and the short commit of a Git
  // deploy, the short hash of a CI build, or the placeholder page.
  function source(r) {
    if (r.ref) { return r.ref + (r.commit ? ' @ ' + r.commit.slice(0, 7) : '') + (r.dir ? ' · /' + r.dir : ''); }
    if (r.artifact) { return 'build ' + r.artifact.slice(0, 12) + (r.branch ? ' · ' + r.branch : ''); }
    return 'Initial page';
  }

  // What the check after a PHP switch found, and processes that did not restart.
  function healthLine(res) {
    if (!res) { return; }
    var h = res.health;
    if (h && h.checked === false && h.note) { line('Check after the switch: ' + h.note + '.'); }
    if (h && h.checked) { line('Check after the switch: HTTP ' + h.status + (h.note ? ' (' + h.note + ')' : '') + '.'); }
    if (res.not_restarted && res.not_restarted.length) { line('These processes did not restart: ' + res.not_restarted.join(', ') + '.'); }
    if (res.warning) { line('Warning: ' + res.warning + '.'); }
  }

  function loadReleases() {
    return J.get(base + '/deployments').then(function (j) {
      var box = document.getElementById('releases');
      if (!j) { return; }
      box.textContent = '';
      if (j.error) { box.appendChild(J.el('div', 'u1qazhe3 empty', 'Could not load releases. Is the agent running?')); return; }
      lastReleases = j; drawTiles(j);
      var live = j.releases.filter(function (r) { return r.live; })[0];
      document.getElementById('live').textContent = live ? live.id : '–';
      document.getElementById('live-sub').textContent = live && live.ref ? live.ref + (live.commit ? ' @ ' + live.commit.slice(0, 7) : '') + ' · ' + (live.repo || '') : live && live.artifact ? source(live) : 'Placeholder page';
      if (!j.releases.length) { box.appendChild(J.el('div', 'u1qazhe3 empty', 'No releases yet.')); }
      j.releases.forEach(function (r) {
        var row = J.el('div', 'u12eby6b');
        var t = J.el('div', 'uckcaff');
        t.appendChild(J.el('div', 'm uc5cz4b', r.id));
        t.appendChild(J.el('div', 'u5aig9x', source(r)));
        row.appendChild(t);
        // A prepared release (PHP release mode) was never live: it is switched
        // to from the Prepared releases card, never rolled back to.
        row.appendChild(J.el('span', r.live ? 'u157t3k7' : 'udsyzcy', r.live ? 'Live' : r.prepared ? (r.expired ? 'Prepared, expired' : 'Prepared') : 'Kept'));
        var b = J.el('button', r.live || r.prepared ? 'uj6wsm7' : 'u1kqmo6m', 'Roll back');
        b.type = 'button';
        b.disabled = r.live || r.prepared;
        b.addEventListener('click', function () { rollback(r.id); });
        row.appendChild(b);
        box.appendChild(row);
      });
    });
  }

  function rollback(id) {
    var c = 'ok';
    if (!c) { return; }
    withCode(c.trim(), function () { return J.post(base + '/rollback', { release: id }); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not roll back.'); }
      line('Rolled back to ' + id + (r.data && r.data.note ? '. ' + r.data.note : ''));
      healthLine(r.data);
      return loadReleases();
    }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  // What was typed last, so the deploy and auto-deploy dialogs start from it.
  var dv = { repo: '', ref: 'main', dir: '' };
  function field(ph, val) {
    var i = J.el('input', 'field');
    i.placeholder = ph; i.value = val || ''; i.autocomplete = 'off'; i.spellcheck = false; i.autocapitalize = 'none';
    return i;
  }
  function frow(label, node, hint) {
    var r = J.el('div', 'jj-frow');
    r.appendChild(J.el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(J.el('div', 'jj-fhint', hint)); }
    return r;
  }
  // The three things that say where the code is, shared by Deploy and Auto-deploy.
  function sourceFields(body) {
    var repo = field('https://github.com/owner/repo.git or git@github.com:owner/repo.git', dv.repo);
    var ref = field('main', dv.ref);
    var dir = field('Optional, for example dist', dv.dir);
    body.appendChild(frow('Repository', repo, 'An HTTPS address, or an SSH address if you added the deploy key to the repository.'));
    body.appendChild(frow('Branch or tag', ref));
    body.appendChild(frow('Folder to publish', dir, 'Leave empty to publish the whole repository.'));
    return {
      repo: repo,
      read: function () { dv.repo = repo.value.trim(); dv.ref = ref.value.trim() || 'main'; dv.dir = dir.value.trim(); return dv; }
    };
  }

  function deployDialog() {
    var hasPrepare = !!document.getElementById('prepare-only');
    J.modal('Deploy from Git', function (body, close) {
      var src = sourceFields(body);
      var kb = J.el('button', 'jj-linkbtn', 'Private repository? Show the deploy key');
      kb.type = 'button';
      kb.addEventListener('click', function () { keyBtn.click(); });
      body.appendChild(kb);
      var prep = null;
      if (hasPrepare) {
        var lab = J.el('label', 'jj-prepare-opt');
        prep = J.el('input'); prep.type = 'checkbox';
        lab.appendChild(prep);
        lab.appendChild(document.createTextNode(' Prepare only (not live: run its commands, then switch)'));
        body.appendChild(lab);
      }
      var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Deploy'); go.type = 'button';
      go.addEventListener('click', function () {
        var v = src.read();
        if (!v.repo) { msg.textContent = 'Type the repository first.'; src.repo.focus(); return; }
        var req = { repo: v.repo, ref: v.ref, dir: v.dir };
        if (prep && prep.checked) { req.prepare = true; }
        go.disabled = true; msg.textContent = '';
        J.withCode(function () { return J.post(base + '/deploy', req); }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the deployment.'); }
          close();
          line('Downloading ' + v.ref + ' (nothing from the repository is run)...');
          poll(r.data.job);
        }).catch(function (err) {
          if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
          go.disabled = false;
        });
      });
      body.appendChild(go);
      setTimeout(function () { src.repo.focus(); }, 0);
    });
  }
  document.getElementById('deploy-open').addEventListener('click', deployDialog);

  document.getElementById('logs-btn').addEventListener('click', function () {
    J.get(base + '/app/logs').then(function (j) {
      if (!j) { return; }
      showTerm('App logs');
      if (j.error) { line('There are no logs: this site is not an app, or you are not an administrator.'); return; }
      out.appendChild(J.el('div', '', j.logs || 'No log lines yet.'));
    });
  });

  document.getElementById('key-btn').addEventListener('click', function () {
    var c = 'ok';
    if (!c) { return; }
    withCode(c.trim(), function () { return J.post(base + '/deploy-key'); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not get the key.'); }
      J.reveal('Deploy key', 'Add this as a read-only deploy key in the repository\'s settings, so this server can read a private repository.', r.data.public_key);
    }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  });

  // Automatic deployment from a GitHub or GitLab push.
  var keyBtn = document.getElementById('key-btn');
  var hookBtn = J.el('button', keyBtn.className, 'Auto-deploy');
  hookBtn.type = 'button';
  keyBtn.parentNode.insertBefore(hookBtn, keyBtn.nextSibling);
  function setHook(v) {
    var body = v === 'off' ? null : { provider: v, repo: dv.repo, ref: dv.ref, dir: dv.dir };
    return withCode('ok', function () {
      return body ? J.post(base + '/webhook', body) : fetch(base + '/webhook', {
        method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
      }).then(function (r) { return r.json().then(function (d) { return { status: r.status, data: d }; }); });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not change auto-deploy.'); }
      if (body) {
        var gh = v === 'github';
        J.reveal('Webhook for ' + (gh ? 'GitHub' : 'GitLab'),
          'In the repository open Settings, Webhooks, add a webhook, and paste these. The secret is shown only once. Replace <your-public-address> with the address people reach this panel\'s /hooks on.',
          'Payload URL: https://<your-public-address>' + r.data.path + '\nSecret: ' + r.data.secret +
          (gh ? '\nContent type: application/json\nEvents: just the push event' : '\nTrigger: push events'));
      } else { J.toast('Auto-deploy is off.'); }
      loadHook();
    }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }
  hookBtn.addEventListener('click', function () {
    J.get(base + '/webhook').then(function (st) {
      var on = st && st.enabled;
      J.modal('Auto-deploy', function (body, close) {
        body.appendChild(J.el('p', 'jj-dtext', on
          ? 'Auto-deploy is on (' + st.provider + ', branch ' + st.ref + '). To change it, fill this in again; you get a new webhook address and secret.'
          : 'Every push to the branch below deploys it by itself. You get a webhook address and a secret to paste into the repository\'s settings (Settings, Webhooks).'));
        var src = sourceFields(body);
        // The provider is read from the address; only when it cannot be (a self-hosted server) is it asked.
        var prov = J.el('select', 'field'); prov.setAttribute('aria-label', 'Provider');
        [['github', 'GitHub (or compatible)'], ['gitlab', 'GitLab']].forEach(function (o) { var op = J.el('option', '', o[1]); op.value = o[0]; prov.appendChild(op); });
        var provRow = frow('Provider', prov, 'The address does not say which one this is. It decides how the push is signed.');
        provRow.hidden = true;
        body.appendChild(provRow);
        function guess() {
          var u = src.repo.value;
          if (/github\.com[:/]/i.test(u)) { prov.value = 'github'; provRow.hidden = true; }
          else if (/gitlab\.com[:/]/i.test(u)) { prov.value = 'gitlab'; provRow.hidden = true; }
          else { provRow.hidden = !u.trim() || /^\s*$/.test(u); if (st && st.provider) { prov.value = st.provider; } }
        }
        src.repo.addEventListener('input', guess);
        guess();
        var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
        var go = J.el('button', 'fm-btn fm-primary jj-addgo', on ? 'Set up again' : 'Set up auto-deploy'); go.type = 'button';
        go.addEventListener('click', function () {
          var v = src.read();
          if (!v.repo) { msg.textContent = 'Type the repository first.'; src.repo.focus(); return; }
          close(); setHook(prov.value);
        });
        body.appendChild(go);
        if (on) {
          var row = J.el('div', 'jj-ask-row');
          var off = J.el('button', 'fm-btn jj-confirm-go', 'Turn auto-deploy off'); off.type = 'button';
          off.addEventListener('click', function () { close(); setHook('off'); });
          row.appendChild(off);
          body.appendChild(row);
        }
      });
    }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  });

  function poll(id) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { poll(id); }, 2000); return; }
      var prepared = j && j.state === 'ok' && j.result && j.result.result === 'prepared';
      line(prepared ? 'Done. Release ' + j.result.release + ' is prepared, not live: run its commands and switch on the Prepared releases card.'
        : j && j.state === 'ok' ? 'Done. The new release is live.' : 'Failed: ' + ((j && j.error) || 'the task did not finish.'));
      healthLine(j && j.state === 'ok' ? j.result : null);
      loadReleases();
    });
  }

  // The actions are rows with a title, a line of what they do and a button, like the Overview's Actions:
  // pills in a row look like tabs, and nobody knows they act.
  (function () {
    var holder = document.querySelector('.dkey');
    var out = document.getElementById('key-out');
    if (!holder) { return; }
    function actRow(title, text, btn, label, primary) {
      var r = J.el('div', 'jj-act');
      var t = J.el('div', 'jj-act-text');
      t.appendChild(J.el('div', 'jj-act-title', title));
      t.appendChild(J.el('div', 'jj-act-sub', text));
      r.appendChild(t);
      btn.className = 'envlink iconbtn' + (primary ? ' jj-actgo' : '');
      btn.textContent = label;
      r.appendChild(btn);
      return r;
    }
    var rows = [
      actRow('Deploy a branch or tag', 'Downloads it and switches the site to it.', document.getElementById('deploy-open'), 'Deploy now', true),
      actRow('Auto-deploy', 'Deploys by itself when you push to GitHub or GitLab.', hookBtn, 'Set up')
    ];
    var logsRow = actRow('App logs', 'The output of the running app.', document.getElementById('logs-btn'), 'Show logs');
    logsRow.hidden = true;
    rows.push(logsRow);
    holder.textContent = '';
    rows.forEach(function (r) { holder.appendChild(r); });
    if (out) { holder.appendChild(out); }
    // Only an app has logs.
    J.get('/api/v1/sites').then(function (j) {
      var s = j && (j.sites || []).filter(function (x) { return x.domain === site; })[0];
      if (s && s.kind === 'app') { logsRow.hidden = false; }
    });
  })();

  loadReleases();
})();
