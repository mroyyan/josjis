// Containers: a list with a menu per row, and "Run container" as a dialog.
(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('list');
  var card = document.getElementById('dockercard');
  var runBtn = document.getElementById('run-open');
  var ready = false;
  var sites = [], webserver = '';
  var pending = {}; // containers being created: name -> { name, image, state, error }

  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var X_ICON = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
  var MORE_ICON = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';

  function modal(title, build, cls) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask ' + (cls || '');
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
    return dlg;
  }

  function poll(id, done) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { poll(id, done); }, 2500); return; }
      done(j && j.state === 'ok' ? '' : ((j && j.error) || 'The task did not finish.'));
    });
  }

  // ---- The list ---------------------------------------------------------------
  function stateDot(c) {
    var s = el('span', 'jj-dstate jj-dstate-' + (c.state === 'running' ? 'on' : 'off'));
    s.appendChild(document.createTextNode(c.state === 'running' ? 'Running' : (c.state || 'Stopped').replace(/^./, function (m) { return m.toUpperCase(); })));
    return s;
  }

  function hostPort(c) {
    var m = /127\.0\.0\.1:(\d+)->/.exec(c.ports || '');
    return m ? parseInt(m[1], 10) : 0;
  }
  function siteFor(c) {
    var port = hostPort(c);
    if (!port) { return null; }
    for (var i = 0; i < sites.length; i++) { if (sites[i].kind === 'proxy' && sites[i].port === port) { return sites[i]; } }
    return null;
  }
  function siteURL(s) { return ((webserver === 'caddy' || s.tls) ? 'https://' : 'http://') + s.domain; }

  function row(c) {
    var r = el('div', 'jj-trow');
    var name = el('span', 'jj-tcell jj-tname');
    name.appendChild(el('strong', '', c.name));
    name.appendChild(el('small', '', c.image));
    r.appendChild(name);
    var st = el('span', 'jj-tcell');
    st.appendChild(stateDot(c));
    if (c.status) { st.appendChild(el('small', 'jj-tsub', c.status)); }
    r.appendChild(st);
    var pc = el('span', 'jj-tcell');
    pc.appendChild(el('span', 'jj-tmono', c.ports || '–'));
    var site = siteFor(c);
    if (site) {
      var link = el('a', 'jj-dlink', site.domain);
      link.href = siteURL(site); link.target = '_blank'; link.rel = 'noopener noreferrer';
      pc.appendChild(link);
    }
    r.appendChild(pc);
    var act = el('span', 'jj-tcell jj-tacts');
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn');
    more.type = 'button';
    more.setAttribute('aria-label', 'More for ' + c.name);
    more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = MORE_ICON;
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      J.menu(wrap, [
        c.state === 'running' ? { label: 'Stop', run: function () { op(c, 'stop'); } } : { label: 'Start', run: function () { op(c, 'start'); } },
        { label: 'Restart', run: function () { op(c, 'restart'); } },
        { label: 'Logs', run: function () { logs(c); } },
        hostPort(c) ? null : undefined,
        hostPort(c) ? (site ? { label: 'Unpublish ' + site.domain, run: function () { unpublish(c, site); } } : { label: 'Publish on a domain…', run: function () { publish(c); } }) : undefined,
        null,
        { label: 'Remove…', danger: true, run: function () { remove(c); } }
      ].filter(function (i) { return i !== undefined; }));
    });
    wrap.appendChild(more);
    act.appendChild(wrap);
    r.appendChild(act);
    return r;
  }

  function pendRow(c) {
    var r = el('div', 'jj-trow');
    var name = el('span', 'jj-tcell jj-tname');
    name.appendChild(el('strong', '', c.name));
    name.appendChild(el('small', '', c.image));
    r.appendChild(name);
    var st = el('span', 'jj-tcell');
    if (c.state === 'failed') {
      st.appendChild(el('span', 'jj-dstate jj-dstate-bad', 'Failed'));
      st.appendChild(el('small', 'jj-tsub', c.error));
    } else {
      st.appendChild(el('span', 'jj-dstate jj-dstate-pull', 'Pulling image'));
      st.appendChild(el('small', 'jj-tsub', 'Downloading, then starting'));
    }
    r.appendChild(st);
    r.appendChild(el('span', 'jj-tcell jj-tmono', '–'));
    var act = el('span', 'jj-tcell jj-tacts');
    if (c.state === 'failed') {
      var x = el('button', 'fm-btn fm-small fm-morebtn');
      x.type = 'button'; x.setAttribute('aria-label', 'Dismiss'); x.innerHTML = X_ICON;
      x.addEventListener('click', function () { delete pending[c.name]; load(); });
      act.appendChild(x);
    }
    r.appendChild(act);
    return r;
  }

  function op(c, verb) {
    J.withCode(function () { return J.post('/api/v1/docker/containers/' + encodeURIComponent(c.name) + '/' + verb, {}); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
      J.toast(c.name + ': ' + verb + ' done.');
      return load();
    }).catch(function (e) { if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  function remove(c) {
    modal('Remove ' + c.name + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The container is deleted and its data is lost. The image stays on the server.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove container');
      go.type = 'button';
      body.appendChild(go);
      go.addEventListener('click', function () {
        go.disabled = true;
        J.withCode(function () { return J.post('/api/v1/docker/containers/' + encodeURIComponent(c.name) + '/remove', {}); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not remove it.'); }
          close(); J.toast('Removed ' + c.name + '.'); return load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
    }, 'jj-dbmodal');
  }

  function publish(c) {
    var port = hostPort(c);
    modal('Publish ' + c.name, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Serves this container on a domain through the web server, so it is reachable from the internet. The domain must already point at this server.'));
      var d = field(body, 'Domain', input('app.example.com'));
      d.maxLength = 253; d.autocapitalize = 'off';
      body.lastChild.appendChild(el('div', 'jj-fhint', 'Forwards to 127.0.0.1:' + port + '.' + (webserver && webserver !== 'caddy' ? ' Turn on HTTPS afterwards from the site’s page.' : ' HTTPS is set up automatically.')));
      var msgEl = el('div', 'jj-dmsg'); msgEl.setAttribute('role', 'alert'); body.appendChild(msgEl);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Publish');
      go.type = 'button';
      body.appendChild(go);
      function start() {
        var dom = d.value.trim().toLowerCase();
        if (!dom) { msgEl.textContent = 'Enter the domain to use.'; return; }
        go.disabled = true; msgEl.textContent = '';
        J.withCode(function () { return J.post('/api/v1/sites', { domain: dom, kind: 'proxy', port: port }); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not publish it.'); }
          close();
          J.toast(c.name + ' is now served on ' + dom + '.');
          return load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { msgEl.textContent = e.message; } });
      }
      go.addEventListener('click', start);
      d.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') { start(); } });
      setTimeout(function () { d.focus(); }, 0);
    }, 'jj-dbmodal');
  }

  function unpublish(c, s) {
    modal('Unpublish ' + s.domain + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', s.domain + ' stops serving ' + c.name + '. The container keeps running on 127.0.0.1.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Unpublish');
      go.type = 'button';
      body.appendChild(go);
      go.addEventListener('click', function () {
        go.disabled = true;
        J.withCode(function () {
          return fetch('/api/v1/sites/' + encodeURIComponent(s.domain), {
            method: 'DELETE', credentials: 'same-origin',
            headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
          }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not unpublish it.'); }
          close(); J.toast(s.domain + ' is no longer served.'); return load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
    }, 'jj-dbmodal');
  }

  function logs(c) {
    J.get('/api/v1/docker/containers/' + encodeURIComponent(c.name) + '/logs').then(function (l) {
      if (!l || l.error) { J.toast('Could not read the log.', true); return; }
      modal('Log of ' + c.name, function (body) {
        var pre = el('pre', 'jj-logbox', l.logs || '(empty)');
        body.appendChild(pre);
        setTimeout(function () { pre.scrollTop = pre.scrollHeight; }, 0);
      }, 'jj-logmodal');
    });
  }

  function load() {
    return Promise.all([J.get('/api/v1/docker'), J.get('/api/v1/sites')]).then(function (both) {
      var j = both[0];
      if (!j) { return; }
      var sj = both[1];
      sites = (sj && sj.sites) || []; webserver = (sj && sj.webserver) || '';
      list.textContent = '';
      var head = document.getElementById('dhead');
      if (j.error) {
        ready = false;
        runBtn.disabled = true;
        if (head) { head.hidden = true; }
        var note = el('div', 'jj-empty jj-dnote');
        note.appendChild(el('strong', '', j.error === 403 ? 'Only administrators can manage containers.' : 'Docker is not ready.'));
        if (j.error !== 403) {
          note.appendChild(el('span', '', 'Install it from Components, then come back.'));
          var a = el('a', 'fm-btn fm-primary', 'Open Components');
          a.href = '/components';
          note.appendChild(a);
        }
        list.appendChild(note);
        return;
      }
      ready = true;
      runBtn.disabled = false;
      var have = {};
      j.containers.forEach(function (c) { have[c.name] = true; });
      var rows = [];
      Object.keys(pending).forEach(function (n) { if (!have[n]) { rows.push(pending[n]); } });
      rows = rows.concat(j.containers);
      if (head) { head.hidden = !rows.length; }
      card.classList.toggle('jj-isempty', !rows.length);
      if (!rows.length) {
        list.appendChild(emptyState());
        return;
      }
      J.paginate(list, rows, function (c) { return c.state === 'pulling' || c.state === 'failed' ? pendRow(c) : row(c); }, { rowHeight: 62 });
    });
  }

  // ---- Run container ---------------------------------------------------------
  function parseEnv(text) {
    var env = {};
    text.split('\n').forEach(function (l) {
      l = l.trim();
      if (!l) { return; }
      var i = l.indexOf('=');
      if (i < 1) { throw new Error('Environment lines look like KEY=value.'); }
      env[l.slice(0, i)] = l.slice(i + 1);
    });
    return env;
  }

  function field(body, label, input, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(input);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    body.appendChild(r);
    return input;
  }
  function input(ph, numeric) {
    var i = el('input', 'field');
    i.placeholder = ph; i.autocomplete = 'off'; i.spellcheck = false;
    if (numeric) { i.inputMode = 'numeric'; }
    return i;
  }

  function rnd() {
    var a = new Uint8Array(12); crypto.getRandomValues(a);
    return Array.prototype.map.call(a, function (x) { return (x % 36).toString(36); }).join('');
  }
  var PRESETS = [
    { t: 'Redis', d: 'In-memory cache and queue', name: 'cache', image: 'redis:7', host: '6379', port: '6379', mem: '256' },
    { t: 'PostgreSQL', d: 'Relational database', name: 'postgres', image: 'postgres:16', host: '5433', port: '5432', mem: '512', env: function () { return 'POSTGRES_PASSWORD=' + rnd(); } },
    { t: 'Nginx', d: 'Web server and proxy', name: 'web', image: 'nginx:alpine', host: '8080', port: '80', mem: '128' },
    { t: 'Memcached', d: 'Simple object cache', name: 'memcached', image: 'memcached:1.6', host: '11211', port: '11211', mem: '128' }
  ];
  function emptyState() {
    var w = el('div', 'jj-dempty');
    w.appendChild(el('strong', '', 'No containers yet'));
    w.appendChild(el('span', 'jj-dsub', 'Start from a ready-made setup, or run any image you like.'));
    var g = el('div', 'jj-dtiles');
    PRESETS.forEach(function (p) {
      var b = el('button', 'jj-dtile');
      b.type = 'button';
      b.appendChild(el('span', 'jj-dtile-t', p.t));
      b.appendChild(el('span', 'jj-dtile-d', p.d));
      b.appendChild(el('span', 'jj-dtile-i', p.image));
      b.addEventListener('click', function () { if (ready) { runDialog(p); } });
      g.appendChild(b);
    });
    w.appendChild(g);
    return w;
  }

  // Suggestions under the image field: images already on the server first,
  // then Docker Hub results while typing.
  // Ports, memory and the environment a well-known image needs, keyed by its
  // repository name without namespace or tag.
  var KNOWN = {
    redis: { name: 'cache', port: '6379', mem: '256' },
    memcached: { name: 'memcached', port: '11211', mem: '128' },
    nginx: { name: 'web', port: '80', host: '8080', mem: '128' },
    postgres: { name: 'postgres', port: '5432', host: '5433', mem: '512', env: function () { return 'POSTGRES_PASSWORD=' + rnd(); } },
    mariadb: { name: 'mariadb', port: '3306', host: '3307', mem: '512', env: function () { return 'MARIADB_ROOT_PASSWORD=' + rnd(); } },
    mysql: { name: 'mysql', port: '3306', host: '3307', mem: '512', env: function () { return 'MYSQL_ROOT_PASSWORD=' + rnd(); } },
    mongo: { name: 'mongo', port: '27017', mem: '512', env: function () { return 'MONGO_INITDB_ROOT_USERNAME=admin\nMONGO_INITDB_ROOT_PASSWORD=' + rnd(); } },
    rabbitmq: { name: 'rabbitmq', port: '5672', mem: '512', env: function () { return 'RABBITMQ_DEFAULT_USER=admin\nRABBITMQ_DEFAULT_PASS=' + rnd(); } }
  };
  function known(image) {
    var base = image.split('@')[0].split(':')[0].split('/').pop();
    return KNOWN[base] || null;
  }

  function suggest(inp, onPick) {
    var box = el('div', 'jj-sugg'); box.hidden = true;
    inp.parentNode.classList.add('jj-suggwrap');
    inp.parentNode.appendChild(box);
    var local = null, timer = 0, seq = 0, hub = [], hubNote = '', searching = false;
    function draw() {
      var q = inp.value.trim().toLowerCase();
      box.textContent = '';
      var items = (local || []).filter(function (h) { return !q || h.name.toLowerCase().indexOf(q) >= 0; }).slice(0, 6);
      var seen = {};
      items.forEach(function (h) { seen[h.name] = 1; });
      hub.forEach(function (h) { if (!seen[h.name]) { items.push(h); } });
      items.forEach(function (h) {
        var b = el('button', 'jj-sitem'); b.type = 'button';
        var l = el('span', 'jj-sline');
        l.appendChild(el('span', 'jj-sname', h.name));
        if (h.local) { l.appendChild(el('span', 'jj-sbadge jj-sloc', 'On this server')); }
        else if (h.official) { l.appendChild(el('span', 'jj-sbadge jj-sofc', 'Official')); }
        if (h.stars) { l.appendChild(el('span', 'jj-sstar', '★ ' + h.stars)); }
        b.appendChild(l);
        var d = h.local ? h.size : h.description;
        if (d) { b.appendChild(el('span', 'jj-sdesc', d)); }
        b.addEventListener('mousedown', function (e) { e.preventDefault(); inp.value = h.name; box.hidden = true; if (onPick) { onPick(h.name); } });
        box.appendChild(b);
      });
      if (hubNote) { var n = el('span', 'jj-snote' + (searching ? ' jj-snspin' : ''), hubNote); box.appendChild(n); }
      box.hidden = !box.childNodes.length;
    }
    function search() {
      var q = inp.value.trim(), my = ++seq;
      hub = []; hubNote = '';
      if (q.length < 2) { draw(); return; }
      hubNote = 'Searching Docker Hub'; searching = true; draw();
      J.get('/api/v1/docker/images?q=' + encodeURIComponent(q)).then(function (j) {
        if (my !== seq) { return; }
        hubNote = ''; searching = false;
        if (!j || j.error) { hubNote = 'Docker Hub search needs internet access on this server.'; }
        else { hub = j.images || []; if (!hub.length) { hubNote = 'Nothing found on Docker Hub.'; } }
        draw();
      });
    }
    inp.addEventListener('focus', function () {
      if (local === null) {
        local = [];
        J.get('/api/v1/docker/images').then(function (j) { local = (j && j.images) || []; draw(); });
      }
      draw();
    });
    inp.addEventListener('input', function () { clearTimeout(timer); draw(); timer = setTimeout(search, 450); });
    inp.addEventListener('blur', function () { box.hidden = true; });
  }

  function runDialog(pre) {
    pre = pre || {};
    modal('Run container', function (body, close) {
      var name = field(body, 'Name', input('cache'));
      name.value = pre.name || '';
      name.maxLength = 40;
      var image = field(body, 'Image', input('redis:7'));
      image.maxLength = 200;
      image.value = pre.image || '';
      suggest(image, function (n) { applyKnown(n); });
      var pair = el('div', 'jj-pair');
      var hp = input('6379', true), cp = input('6379', true);
      var a = el('div'); a.appendChild(el('label', 'jj-flabel', 'Host port (optional)')); a.appendChild(hp);
      var b = el('div'); b.appendChild(el('label', 'jj-flabel', 'Container port')); b.appendChild(cp);
      pair.appendChild(a); pair.appendChild(b);
      var pr = el('div', 'jj-frow'); pr.appendChild(pair);
      pr.appendChild(el('div', 'jj-fhint', 'A host port is published on 127.0.0.1 only. Put a site in front to expose it.'));
      body.appendChild(pr);
      hp.value = pre.host || ''; cp.value = pre.port || '';
      var auto = {};
      // A field the user typed in is left alone; one that was filled from the
      // previous image follows the new choice, and is emptied when the new
      // image has no suggestion for it.
      function fill(el_, key, val) {
        val = val === undefined ? '' : val;
        if (!el_.value || el_.value === auto[key]) { el_.value = val; auto[key] = val; }
      }
      function applyKnown(n) {
        var k = known(n) || {};
        fill(name, 'name', k.name); fill(hp, 'hp', k.host || k.port); fill(cp, 'cp', k.port); fill(mem, 'mem', k.mem);
        fill(envText, 'env', k.env ? k.env() : '');
      }
      var mem = field(body, 'Memory limit in MB', input('256', true));
      mem.value = pre.mem || '';
      var envText = el('textarea', 'field jj-textarea');
      envText.rows = 3; envText.spellcheck = false; envText.placeholder = 'KEY=value';
      if (pre.env) { envText.value = pre.env(); }
      if (pre.image) { auto = { name: name.value, hp: hp.value, cp: cp.value, mem: mem.value, env: envText.value }; }
      field(body, 'Environment', envText, 'One KEY=value per line.');
      var msgEl = el('div', 'jj-dmsg'); msgEl.setAttribute('role', 'alert'); body.appendChild(msgEl);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Run container');
      go.type = 'button';
      body.appendChild(go);
      function start() {
        if (!name.value.trim() || !image.value.trim()) { msgEl.textContent = 'A name and an image are needed.'; return; }
        var payload;
        try {
          payload = {
            name: name.value.trim(), image: image.value.trim(),
            host_port: parseInt(hp.value, 10) || 0, container_port: parseInt(cp.value, 10) || 0,
            memory_mb: parseInt(mem.value, 10) || 0, env: parseEnv(envText.value)
          };
        } catch (err) { msgEl.textContent = err.message; return; }
        go.disabled = true; msgEl.textContent = '';
        J.withCode(function () { return J.post('/api/v1/docker/containers', payload); }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
          // The dialog closes at once; the list shows the pull as it happens.
          var p = { name: payload.name, image: payload.image, state: 'pulling', error: '' };
          pending[p.name] = p;
          close(); load();
          poll(r.data.job, function (err) {
            if (err) {
              p.state = 'failed'; p.error = err.length > 140 ? err.slice(0, 140) + '…' : err;
              J.toast('Could not start ' + p.name + '.', true);
            } else {
              delete pending[p.name];
              J.toast('Started ' + p.name + '.');
            }
            load();
          });
        }).catch(function (err) { go.disabled = false; if (err.message !== 'Cancelled.') { msgEl.textContent = err.message; } });
      }
      go.addEventListener('click', start);
      setTimeout(function () { name.focus(); }, 0);
    }, 'jj-addsite');
  }

  runBtn.addEventListener('click', function () { if (ready) { runDialog(); } });
  load();
})();
