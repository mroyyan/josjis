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
      body.appendChild(frow('Valid for (days)', days, 'Up to 365. Empty means 90.'));
      body.appendChild(el('p', 'jj-fhint', 'The key is shown once and only its hash is stored.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Create the key'); go.type = 'button';
      go.addEventListener('click', function () {
        var req = { name: name.value.trim() };
        if (days.value.trim() !== '') { req.expires_days = parseInt(days.value, 10); }
        if (!req.name) { msg.textContent = 'Give the key a name.'; return; }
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

  function draw(arts, keys) {
    host.textContent = '';
    var c = J.card('Builds from CI', 'Offered with an artifact key; you activate them');
    if (!arts.length) {
      c.appendChild(el('div', 'jj-act-sub', 'No build is waiting. CI offers one with: josjis artifacts upload ' + site + ' build.tar.gz'));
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
        // A build tagged with a branch can be tried on its own address first (Caddy only; the card below says if it cannot).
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

    var kc = J.card('Artifact keys', 'One site, one job: upload');
    if (keys === null) {
      kc.appendChild(el('div', 'jj-act-sub', 'Only administrators manage artifact keys.'));
    } else {
      if (!keys.length) { kc.appendChild(el('div', 'jj-act-sub', 'No keys yet.')); }
      keys.forEach(function (k) {
        var row = el('div', 'jj-wptask');
        row.appendChild(el('div', 'jj-act-sub', k.name + ' · ' + k.prefix + '… · ' + (k.active ? 'expires ' + day(k.expires) : 'not active') + ' · last used ' + day(k.last_used)));
        if (k.active) {
          var b = el('button', 'fm-btn fm-danger', 'Revoke'); b.type = 'button';
          b.addEventListener('click', function () { revoke(k); });
          row.appendChild(b);
        }
        kc.appendChild(row);
      });
      var nb = el('button', 'fm-btn', 'New key'); nb.type = 'button';
      nb.addEventListener('click', newKey);
      kc.appendChild(nb);
    }
    host.appendChild(kc);
  }

  function load() {
    Promise.all([J.get(base + '/artifacts'), J.get(base + '/artifact-keys')]).then(function (r) {
      var arts = r[0] && r[0].artifacts;
      if (!arts) { host.textContent = ''; return; } // another server is selected, or the feature is not available
      draw(arts, r[1] && r[1].keys ? r[1].keys : null);
    });
  }
  load();
  // The Release mode card says when the site is a PHP site in release mode.
  window.addEventListener('jj-release-mode', load);
})();
