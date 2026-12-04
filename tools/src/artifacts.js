// "Builds from CI" on the Deployments page: the builds an artifact key has
// offered (waiting; nothing in them has run), the keys themselves, and the
// activation, which is always a person with a fresh authenticator code.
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
  function size(n) { return !n ? '0 B' : n < 1048576 ? Math.max(1, Math.round(n / 1024)) + ' KB' : (n / 1048576).toFixed(1) + ' MB'; }
  function day(ts) { return ts ? new Date(ts * 1000).toLocaleDateString() : 'never'; }

  var host = el('div', 'jj-artifacts');
  host.id = 'artifacts';
  // The main way of deploying: it leads the left column, above Deploy from Git.
  var left = document.querySelector('.jj-colL');
  if (left) { left.insertBefore(host, left.firstChild); } else { col.appendChild(host); }

  function send(method, path, body) {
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
      done(j);
    });
  }

  function activate(a) {
    J.ask({
      title: 'Put this build live?',
      text: 'It is unpacked into a new release and the site switches to it. Nothing in it is run by the panel, and the current release is kept so you can roll back. Check that the hash is the one your CI printed.',
      details: ['sha256 ' + a.sha256, a.files + ' files, ' + size(a.bytes) + ' unpacked', a.branch ? 'branch ' + a.branch : 'no branch given', 'offered by key ' + a.key + ', ' + new Date(a.uploaded * 1000).toLocaleString()],
      confirm: 'Activate'
    }).then(function (yes) {
      if (!yes) { return; }
      return send('POST', '/artifacts/' + a.sha256 + '/activate', {}).then(function (r) {
        if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start.'); }
        J.toast('Unpacking…');
        poll(r.data.job, function (j) {
          if (j && j.state === 'ok') { J.toast('The build is live.'); window.location.reload(); } else { J.toast((j && j.error) || 'The build was not activated.', true); load(); }
        });
      });
    }).catch(fail);
  }

  // A PHP site in release mode can prepare a build without switching to it
  // (phase 2): its commands run and the switch come afterwards, on the Release mode card.
  function prepare(a) {
    J.ask({
      title: 'Prepare this build?',
      text: 'It is unpacked, checked, made read-only and linked to data/, but not switched to. Nothing in it is run. Then run its commands (migrations, caches) and switch on the Prepared releases card.',
      details: ['sha256 ' + a.sha256, a.files + ' files, ' + size(a.bytes) + ' unpacked', a.branch ? 'branch ' + a.branch : 'no branch given'],
      confirm: 'Prepare'
    }).then(function (yes) {
      if (!yes) { return; }
      return send('POST', '/artifacts/' + a.sha256 + '/activate', { prepare: true }).then(function (r) {
        if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start.'); }
        J.toast('Unpacking…');
        poll(r.data.job, function (j) {
          if (j && j.state === 'ok') { J.toast('Prepared ' + ((j.result && j.result.release) || '') + '; it is not live.'); window.location.reload(); } else { J.toast((j && j.error) || 'The build was not prepared.', true); load(); }
        });
      });
    }).catch(fail);
  }

  function discard(a) {
    J.ask({ title: 'Discard this build?', text: 'The waiting file is deleted. The site is not touched.', details: ['sha256 ' + a.sha256], confirm: 'Discard', danger: true }).then(function (yes) {
      if (!yes) { return; }
      return send('DELETE', '/artifacts/' + a.sha256).then(function (r) {
        if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not discard.'); }
        load();
      });
    }).catch(fail);
  }

  function newKey() {
    J.modal('New artifact key for ' + site, function (body, close) {
      function frow(label, node, hint) {
        var r = el('div', 'jj-frow');
        r.appendChild(el('label', 'jj-flabel', label));
        r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        return r;
      }
      body.appendChild(el('p', 'jj-dtext', 'Your CI uses this key to upload a finished build to this site. It cannot deploy anything else, read data, or reach any other part of the panel.'));
      var name = el('input', 'field'); name.placeholder = 'github-actions'; name.maxLength = 40; name.autocomplete = 'off'; name.spellcheck = false;
      body.appendChild(frow('Name', name, 'So you can tell the keys apart later.'));
      var days = el('input', 'field'); days.placeholder = '90'; days.inputMode = 'numeric'; days.autocomplete = 'off';
      body.appendChild(frow('Valid for (days)', days, 'Up to 365. Empty means 90. A key with a branch, or made while automatic activation is on, is limited to 30 days (empty means 30).'));
      var branch = el('input', 'field'); branch.placeholder = 'main'; branch.maxLength = 100; branch.autocomplete = 'off'; branch.spellcheck = false;
      if (CI.auto && CI.auto.enabled && CI.auto.branch) { branch.value = CI.auto.branch; }
      body.appendChild(frow('Branch (optional)', branch, 'Pins the key to one branch for good: it can only upload builds of that branch, and only such a key can go live by itself. Empty: the key may tag any branch.'));
      var sources = el('input', 'field'); sources.placeholder = '203.0.113.7, 198.51.100.0/24'; sources.autocomplete = 'off'; sources.spellcheck = false;
      body.appendChild(frow('Allowed addresses (optional)', sources, 'Addresses or ranges the key may be used from, separated by commas (up to 16). For GitHub-hosted runners leave it empty, their addresses change. Empty: from anywhere.'));
      body.appendChild(el('p', 'jj-fhint', 'The key is shown once and only its hash is stored.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Create the key'); go.type = 'button';
      go.addEventListener('click', function () {
        var req = { name: name.value.trim() };
        if (days.value.trim() !== '') { req.expires_days = parseInt(days.value, 10); }
        if (!req.name) { msg.textContent = 'Give the key a name.'; return; }
        if (branch.value.trim() !== '') { req.branch = branch.value.trim(); }
        var src = sources.value.split(/[\s,]+/).filter(function (x) { return x !== ''; });
        if (src.length) { req.allowed_sources = src; }
        go.disabled = true; msg.textContent = '';
        send('POST', '/artifact-keys', req).then(function (r) {
          go.disabled = false;
          if (r.status !== 201) { throw new Error((r.data && r.data.error) || 'Could not create the key.'); }
          close();
          J.reveal('Your new artifact key', 'Copy it now into your CI system’s secrets. Only its hash is stored, so it cannot be shown again. It expires on ' + day(r.data.expires) + '.', r.data.key);
          load();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
      setTimeout(function () { name.focus(); }, 0);
    });
  }

  function revoke(k) {
    J.ask({ title: 'Revoke the key “' + k.name + '”?', text: 'Uploads with it stop working at once. Builds it already offered stay waiting.', confirm: 'Revoke', danger: true }).then(function (yes) {
      if (!yes) { return; }
      return send('DELETE', '/artifact-keys/' + k.id).then(function (r) {
        if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not revoke.'); }
        load();
      });
    }).catch(fail);
  }

  var siteInfo = { kind: '', runtime: '' };
  var CI = { auto: null };

  // What the build step of the workflow looks like for this kind of site.
  function buildCommand() {
    if (siteInfo.kind === 'static') { return 'npm ci && npm test && npm run build && tar -czf build.tar.gz -C dist .'; }
    if (siteInfo.kind === 'app' && siteInfo.runtime === 'go') { return 'go test ./... && go build -o app . && tar -czf build.tar.gz app'; }
    if (siteInfo.kind === 'app' && siteInfo.runtime === 'node') { return 'npm ci --omit=dev && tar -czf build.tar.gz --exclude=./.git .'; }
    if (siteInfo.kind === 'app') { return 'tar -czf build.tar.gz --exclude=./.git .'; }
    return 'composer install --no-dev --optimize-autoloader --no-interaction && npm ci && npm run build && tar -czf build.tar.gz --exclude=./.git --exclude=./node_modules --exclude=./storage --exclude=./.env --exclude=./tests .';
  }

  function workflowText(branch) {
    return 'name: deploy\n' +
      'on:\n  push:\n    branches: [' + branch + ']\n' +
      'jobs:\n  deploy:\n    runs-on: ubuntu-latest\n    steps:\n' +
      '      - uses: actions/checkout@v4\n' +
      '      # Your tests and your build; the last command packs the finished files.\n' +
      '      - run: ' + buildCommand() + '\n' +
      '      - name: Send the build to the server\n' +
      '        env:\n' +
      '          JOSJIS_ARTIFACT_KEY: ${{ secrets.JOSJIS_ARTIFACT_KEY }}\n' +
      '          JOSJIS_URL: ${{ secrets.JOSJIS_URL }}\n' +
      '        run: |\n' +
      '          sha=$(sha256sum build.tar.gz | cut -d\' \' -f1)\n' +
      '          curl --fail-with-body -X PUT --data-binary @build.tar.gz \\\n' +
      '            -H "Authorization: Bearer $JOSJIS_ARTIFACT_KEY" -H "Content-Type: application/gzip" \\\n' +
      '            "$JOSJIS_URL/api/v1/sites/' + site + '/artifacts/$sha?branch=${GITHUB_REF_NAME}"\n';
  }

  function workflowDialog() {
    var branch = (CI.auto && CI.auto.branch) || 'main';
    J.modal('Workflow for GitHub Actions', function (body) {
      body.appendChild(el('p', 'jj-dtext', 'Save this as .github/workflows/deploy.yml in your repository. Then add two secrets under Settings, Secrets and variables, Actions:'));
      var ul = el('div', 'jj-dtext');
      ul.appendChild(el('div', 'm', 'JOSJIS_ARTIFACT_KEY  the key from "New key"'));
      ul.appendChild(el('div', 'm', 'JOSJIS_URL  the address of this panel'));
      body.appendChild(ul);
      var pre = el('pre', 'jj-logbox jj-revealbox', workflowText(branch));
      body.appendChild(pre);
      body.appendChild(el('p', 'jj-fhint', 'The runner has to be able to reach the panel at JOSJIS_URL. Replace the build line with your own commands; keep the last one that packs build.tar.gz. Do not run this on pull requests from forks: it would hand your key to someone else\'s code.'));
      var b = el('button', 'fm-btn fm-primary jj-addgo', 'Copy workflow'); b.type = 'button';
      b.addEventListener('click', function () { J.copy(workflowText(branch), b); });
      body.appendChild(b);
    }, 'jj-termdlg');
  }

  function autoDialog() {
    var on = !!(CI.auto && CI.auto.enabled);
    J.modal(on ? 'Automatic go-live' : 'Turn on automatic go-live', function (body, close) {
      function frow(label, node, hint) {
        var r = el('div', 'jj-frow');
        r.appendChild(el('label', 'jj-flabel', label));
        r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        return r;
      }
      body.appendChild(el('p', 'jj-dtext', 'A build that CI uploads from the branch below goes live by itself, with no code from you. A build from any other branch still waits for you.'));
      var br = el('input', 'field'); br.value = (CI.auto && CI.auto.branch) || 'main'; br.autocomplete = 'off'; br.spellcheck = false; br.maxLength = 100;
      body.appendChild(frow('Branch', br, 'Only this branch goes live by itself.'));
      body.appendChild(el('p', 'jj-fhint', 'Anyone who holds the CI key, or can run your workflow, can then change this site. The previous release is put back if the site does not answer after the switch, and after three failures in a row this option turns itself off.'));
      var cf = el('input', 'field'); cf.placeholder = site; cf.autocomplete = 'off'; cf.spellcheck = false;
      body.appendChild(frow('Type the domain to confirm', cf));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      function put(req, btn) {
        btn.disabled = true; msg.textContent = '';
        send('PUT', '/artifacts/auto', req).then(function (r) {
          btn.disabled = false;
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not change it.'); }
          close(); load();
        }).catch(function (e) { btn.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      }
      var go = el('button', 'fm-btn fm-primary jj-addgo', on ? 'Save' : 'Turn on'); go.type = 'button';
      go.addEventListener('click', function () {
        if (!br.value.trim()) { msg.textContent = 'Name the branch.'; return; }
        if (cf.value.trim() !== site) { msg.textContent = 'Type ' + site + ' to confirm.'; cf.focus(); return; }
        put({ enabled: true, branch: br.value.trim(), confirm: site }, go);
      });
      body.appendChild(go);
      if (on) {
        var row = el('div', 'jj-ask-row');
        var off = el('button', 'fm-btn jj-confirm-go', 'Turn it off'); off.type = 'button';
        off.addEventListener('click', function () {
          if (cf.value.trim() !== site) { msg.textContent = 'Type ' + site + ' to confirm.'; cf.focus(); return; }
          put({ enabled: false, branch: '', confirm: site }, off);
        });
        row.appendChild(off);
        body.appendChild(row);
      }
    });
  }

  function stepRow(n, done, title, text, label, onClick) {
    var r = el('div', 'jj-act');
    var dot = el('span', 'jj-stepdot' + (done ? ' done' : ''), done ? '✓' : String(n));
    r.appendChild(dot);
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', title));
    t.appendChild(el('div', 'jj-act-sub', text));
    r.appendChild(t);
    if (label) {
      var b = el('button', 'envlink iconbtn', label); b.type = 'button';
      b.addEventListener('click', onClick);
      r.appendChild(b);
    }
    return r;
  }

  function draw(arts, keys) {
    host.textContent = '';
    var c = J.card('Builds from CI', 'push, CI builds, upload, live');
    var activeKeys = (keys || []).filter(function (k) { return k.active; });
    if (keys === null) {
      c.appendChild(el('div', 'jj-act-sub', 'Only administrators set up CI.'));
    } else {
      c.appendChild(stepRow(1, activeKeys.length > 0, 'Upload key',
        activeKeys.length ? activeKeys.length + ' active: ' + activeKeys.map(function (k) { return k.name; }).join(', ') + '.' : 'Your CI needs a key to upload builds to this site.',
        'New key', newKey));
      var n = 2;
      if (CI.auto) {
        c.appendChild(stepRow(n, !!CI.auto.enabled, 'Go live by itself',
          CI.auto.enabled ? 'On for branch ' + CI.auto.branch + '. Builds from other branches wait for you.' : 'Off: every build waits until you activate it with your code.',
          CI.auto.enabled ? 'Change' : 'Turn on', autoDialog));
        n++;
      }
      c.appendChild(stepRow(n, false, 'Workflow', 'The file for GitHub Actions, with this site and the right commands filled in.', 'Show workflow', workflowDialog));
      if (activeKeys.length) {
        var kl = el('div', 'jj-keylist');
        keys.forEach(function (k) {
          var row = el('div', 'jj-wptask');
          row.appendChild(el('div', 'jj-act-sub', k.name + ' · ' + k.prefix + '… · ' + (k.active ? 'expires ' + day(k.expires) : 'not active') + (k.branch ? ' · branch ' + k.branch : '') + (k.allowed_sources && k.allowed_sources.length ? ' · from ' + k.allowed_sources.join(', ') : '') + ' · last used ' + day(k.last_used)));
          if (k.active) {
            var b = el('button', 'fm-btn fm-danger', 'Revoke'); b.type = 'button';
            b.addEventListener('click', function () { revoke(k); });
            row.appendChild(b);
          }
          kl.appendChild(row);
        });
        c.appendChild(J.more('', [], 'Keys'));
        c.lastChild.querySelector('details').appendChild(kl);
      }
    }
    c.appendChild(el('div', 'jj-sub-title', 'Waiting for you'));
    if (!arts.length) {
      c.appendChild(el('div', 'jj-act-sub', 'No build is waiting.'));
    }
    arts.forEach(function (a) {
      var row = el('div', 'jj-wptask');
      var t = el('div', 'jj-act-sub');
      t.appendChild(el('strong', '', a.sha256.slice(0, 12) + '…'));
      t.appendChild(document.createTextNode(' · ' + a.files + ' files · ' + size(a.size) + (a.branch ? ' · branch ' + a.branch : '') + ' · key ' + a.key + ' · ' + new Date(a.uploaded * 1000).toLocaleString()));
      row.appendChild(t);
      var acts = el('div', 'jj-wptools');
      var go = el('button', 'fm-btn fm-primary', 'Activate'); go.type = 'button';
      go.addEventListener('click', function () { activate(a); });
      var no = el('button', 'fm-btn', 'Discard'); no.type = 'button';
      no.addEventListener('click', function () { discard(a); });
      acts.appendChild(go);
      if (window.JJReleaseMode && window.JJReleaseMode.releases) {
        var pr = el('button', 'fm-btn', 'Prepare'); pr.type = 'button';
        pr.title = 'Unpack and check it without switching: run its commands first, then switch';
        pr.addEventListener('click', function () { prepare(a); });
        acts.appendChild(pr);
      }
      if (a.branch && window.JJPreview) {
        var pv = el('button', 'fm-btn', 'Preview'); pv.type = 'button';
        pv.title = 'Make or refresh the preview of ' + a.branch + ' from this build; the live site is not touched';
        pv.addEventListener('click', function () { window.JJPreview.create(a.branch, a.sha256); });
        acts.appendChild(pv);
      }
      acts.appendChild(no);
      row.appendChild(acts);
      c.appendChild(row);
    });
    host.appendChild(c);
    if (window.JJDeploy) { window.JJDeploy.setCI({ keys: activeKeys.length, auto: CI.auto || null, waiting: arts.length }); }
  }

  function load() {
    Promise.all([J.get(base + '/artifacts'), J.get(base + '/artifact-keys'), J.get('/api/v1/sites')]).then(function (r) {
      var arts = r[0] && r[0].artifacts;
      if (!arts) { host.textContent = ''; return; } // another server is selected, or the feature is not available
      CI.auto = r[0].auto || null; // only when this version of the server can do it
      var s = r[2] && (r[2].sites || []).filter(function (x) { return x.domain === site; })[0];
      if (s) { siteInfo = { kind: s.kind, runtime: s.runtime || '' }; }
      draw(arts, r[1] && r[1].keys ? r[1].keys : null);
    });
  }
  load();
  // The Release mode card says when the site is a PHP site in release mode.
  window.addEventListener('jj-release-mode', load);
})();
