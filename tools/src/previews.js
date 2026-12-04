// "Previews" on the Deployments page: one temporary copy of the site per
// branch, under its own address, protected by a password and hidden from search
// engines. Caddy only. An administrator makes each one with a fresh code; they
// go away when the branch is deleted (webhook) or after the days you set.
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
  function day(ts) { return ts ? new Date(ts * 1000).toLocaleDateString() : 'never'; }

  var host = el('div', 'jj-previews');
  host.id = 'previews';
  col.appendChild(host);

  function send(method, path, body) {
    return J.withCode(function () {
      return fetch(path, {
        method: method, credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: body ? JSON.stringify(body) : undefined
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }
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

  function create(branch, sha) {
    var body = { branch: branch };
    if (sha) { body.sha256 = sha; }
    return send('POST', base + '/previews', body).then(function (r) {
      if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start.'); }
      J.toast('Making the preview…');
      return poll(r.data.job);
    }).then(function (j) {
      var res = j.result || {}, sec = j.secret;
      J.toast(res.updated ? 'The preview was refreshed.' : 'The preview is ready.');
      if (sec && sec.password) {
        J.reveal('Password of the preview', 'Anyone who opens ' + res.url + ' is asked for this user and password. Copy it now: it is not shown again. You can set another on the preview’s Access page.', 'User: ' + sec.user + '\nPassword: ' + sec.password);
      }
      load();
    }).catch(fail);
  }
  // The "Preview" button of a waiting build calls this.
  window.JJPreview = { create: create };

  function makeDialog() {
    J.modal('Preview a branch', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'A copy of ' + site + ' with its own address, password and an empty environment (no database), built from the branch. Live is only read. Use the Environment page of the preview to give it values.'));
      var br = el('input', 'field'); br.placeholder = 'Branch name, for example feature/login'; br.maxLength = 100; br.autocomplete = 'off'; br.spellcheck = false; br.setAttribute('aria-label', 'Branch');
      body.appendChild(br);
      body.appendChild(el('p', 'jj-fhint', 'The build comes from this site’s own Git repository (set by a Git deploy or auto-deploy). To preview a build from CI instead, press Preview on a waiting build, which carries the branch it was tagged with.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Make the preview'); go.type = 'button';
      go.addEventListener('click', function () {
        var b = br.value.trim();
        if (!b) { msg.textContent = 'Give the branch.'; return; }
        go.disabled = true; close();
        create(b, '').then(function () { go.disabled = false; });
      });
      body.appendChild(go);
      setTimeout(function () { br.focus(); }, 0);
    });
  }

  function configDialog(st) {
    J.modal('Preview settings', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Previews live under one name that you point at this server with a wildcard DNS record (for example *.preview.example.com). Caddy then gets a certificate for each preview by itself.'));
      var d = el('input', 'field'); d.placeholder = 'preview.example.com'; d.value = st.domain || ''; d.autocomplete = 'off'; d.spellcheck = false; d.setAttribute('aria-label', 'Preview domain');
      var mx = el('input', 'field'); mx.placeholder = 'Most previews at once (1 to 10, default 3)'; mx.inputMode = 'numeric'; mx.value = st.configured ? st.max : ''; mx.setAttribute('aria-label', 'Most previews at once');
      var dy = el('input', 'field'); dy.placeholder = 'Days a preview lives (1 to 30, default 7)'; dy.inputMode = 'numeric'; dy.value = st.configured ? st.days : ''; dy.setAttribute('aria-label', 'Days a preview lives');
      [d, mx, dy].forEach(function (x) { body.appendChild(x); });
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      function save(domain) {
        var req = { domain: domain };
        if (domain) { req.max = parseInt(mx.value, 10) || 0; req.days = parseInt(dy.value, 10) || 0; }
        return send('POST', '/api/v1/previews/config', req).then(function (r) {
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
          close(); J.toast('Saved.'); load();
        }).catch(function (e) { msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      }
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save'); go.type = 'button';
      go.addEventListener('click', function () { if (!d.value.trim()) { msg.textContent = 'Give the preview domain, or turn previews off.'; return; } save(d.value.trim().toLowerCase()); });
      body.appendChild(go);
      if (st.configured) {
        var off = el('button', 'fm-btn fm-danger', 'Turn previews off'); off.type = 'button';
        off.addEventListener('click', function () { save(''); });
        body.appendChild(off);
      }
    });
  }

  function remove(p) {
    J.ask({ title: 'Remove the preview?', text: p.domain + ' and its files are deleted. The live site is not touched.', confirm: 'Remove', danger: true }).then(function (yes) {
      if (!yes) { return; }
      return send('DELETE', base + '/previews/' + encodeURIComponent(p.domain)).then(function (r) {
        if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start.'); }
        return poll(r.data.job);
      }).then(function () { J.toast('Removed.'); load(); });
    }).catch(fail);
  }

  function draw(st) {
    host.textContent = '';
    var c = J.card('Previews', 'One temporary copy per branch');
    if (st.caddy === false) {
      var note = st.caddy_note || 'Previews need Caddy as the web server.';
      var cut = note.indexOf('. ');
      if (cut > 0 && cut < note.length - 2) { c.appendChild(J.more(note.slice(0, cut + 1), [note.slice(cut + 2)], 'Why')); }
      else { c.appendChild(el('div', 'jj-act-sub', note)); }
      host.appendChild(c);
      return;
    }
    if (!st.configured) {
      c.appendChild(el('div', 'jj-act-sub', 'Not set up. Choose a name for previews, such as preview.example.com, with a wildcard DNS record that points at this server.'));
    } else {
      c.appendChild(el('div', 'jj-act-sub', 'Under ' + st.domain + ' · at most ' + st.max + ' at once · each lives ' + st.days + ' days' + (typeof st.app_room === 'number' ? ' · memory for ' + st.app_room + ' more app preview' + (st.app_room === 1 ? '' : 's') : '') + '. Each is protected by a password, hidden from search engines, has an empty environment and never touches the live site.'));
      if (!st.previews.length) { c.appendChild(el('div', 'jj-act-sub', 'No previews yet.')); }
      st.previews.forEach(function (p) {
        var row = el('div', 'jj-wptask');
        var t = el('div', 'jj-act-sub');
        var a = el('a', '', p.domain); a.href = p.url; a.target = '_blank'; a.rel = 'noopener noreferrer';
        t.appendChild(a);
        t.appendChild(document.createTextNode(' · branch ' + p.branch + ' · from ' + (p.source === 'artifact' ? 'a CI build' : 'Git') + ' · expires ' + day(p.expires)));
        row.appendChild(t);
        var rm = el('button', 'fm-btn fm-danger', 'Remove'); rm.type = 'button';
        rm.addEventListener('click', function () { remove(p); });
        row.appendChild(rm);
        c.appendChild(row);
      });
    }
    var acts = el('div', 'jj-wptools');
    if (st.configured) {
      var nb = el('button', 'fm-btn fm-primary', 'Preview a branch'); nb.type = 'button';
      nb.addEventListener('click', makeDialog);
      acts.appendChild(nb);
    }
    var cb = el('button', 'fm-btn', 'Settings'); cb.type = 'button';
    cb.addEventListener('click', function () { configDialog(st); });
    acts.appendChild(cb);
    c.appendChild(acts);
    host.appendChild(c);
  }

  function load() {
    J.get(base + '/previews').then(function (st) {
      if (!st || st.error || typeof st.configured === 'undefined') { host.textContent = ''; return; }
      draw(st);
    });
  }
  load();
})();
