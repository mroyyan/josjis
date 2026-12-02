// "Add website" as a dialog over the list of websites.
(function () {
  'use strict';
  var J = window.JJ;

  var KINDS = [
    ['static', 'Static files', 'A folder for your files. Upload them in the Files tab, or deploy from Git.'],
    ['php', 'PHP', 'A folder for a PHP site (such as WordPress) with its own PHP service.'],
    ['wordpress', 'WordPress', 'A ready WordPress: its own PHP service and database are made and set up for you, with the admin account below.'],
    ['proxy', 'Proxy to a port', 'Sends the domain to a program that already listens on this server.'],
    ['app', 'App (Go or Node.js)', 'Runs your application as a service and sends the domain to it.'],
    ['balance', 'Balance servers', 'Shares the domain between two or more servers.']
  ];

  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function row(label, node, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    return r;
  }

  function open() {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-addsite';
    dlg.setAttribute('aria-labelledby', 'jj-as-title');
    var form = el('form');
    form.noValidate = true;
    var title = el('h2', 'd jj-dtitle', 'Add website');
    title.id = 'jj-as-title';
    form.appendChild(title);

    var kind = 'static';
    var domain = el('input', 'field');
    domain.placeholder = 'example.com'; domain.autocomplete = 'off'; domain.spellcheck = false; domain.autocapitalize = 'none';
    form.appendChild(row('Domain', domain));

    var seg = el('div', 'jj-seg');
    seg.setAttribute('role', 'radiogroup');
    seg.setAttribute('aria-label', 'What it serves');
    var segBtns = KINDS.map(function (k) {
      var b = el('button', 'jj-segbtn' + (k[0] === kind ? ' on' : ''), k[1]);
      b.type = 'button';
      b.setAttribute('role', 'radio');
      b.setAttribute('aria-checked', k[0] === kind ? 'true' : 'false');
      b.addEventListener('click', function () { kind = k[0]; refresh(); });
      seg.appendChild(b);
      return b;
    });
    var kindRow = row('What should it serve?', seg);
    var kindHint = el('div', 'jj-fhint');
    kindRow.appendChild(kindHint);
    form.appendChild(kindRow);

    var port = el('input', 'field');
    port.inputMode = 'numeric'; port.placeholder = '3000'; port.autocomplete = 'off';
    var portRow = row('Port it listens on (1024 to 65535)', port);
    form.appendChild(portRow);

    var runtimeHost = el('div', 'scopes');
    var runtimePick = J.select(runtimeHost, { options: [{ value: 'go', label: 'Go (runs the file named app)' }, { value: 'node', label: 'Node.js' }, { value: 'python', label: 'Python (WSGI, with Gunicorn)' }], value: 'go', label: 'Runtime' });
    var runtimeRow = row('Runtime', runtimeHost);
    form.appendChild(runtimeRow);
    runtimeHost.addEventListener('change', refresh);

    var entry = el('input', 'field');
    entry.placeholder = 'server.js'; entry.autocomplete = 'off'; entry.spellcheck = false;
    var entryRow = row('Start file', entry, 'The file Node.js runs, for example server.js.');
    var entryHint = entryRow.querySelector('.jj-fhint') || el('div', 'jj-fhint');
    form.appendChild(entryRow);

    var ups = el('textarea', 'field jj-textarea');
    ups.rows = 3; ups.spellcheck = false;
    ups.placeholder = '10.0.0.2:3000\n10.0.0.3:3000 2';
    var upsRow = row('Servers', ups, 'One address:port per line, 2 to 8. A number after the address is its share of the traffic.');
    form.appendChild(upsRow);

    var lbHost = el('div', 'scopes');
    var lbPick = J.select(lbHost, { options: [{ value: 'round_robin', label: 'Take turns' }, { value: 'least_conn', label: 'Least busy' }, { value: 'failover', label: 'First server, others as backup' }], value: 'round_robin', label: 'Balancing' });
    var lbRow = row('How to share traffic', lbHost);
    form.appendChild(lbRow);

    var verHost = el('div', 'scopes');
    var verPick = J.select(verHost, { options: [{ value: 'default', label: 'Default' }], value: 'default', label: 'PHP version' });
    var verRow = row('PHP version', verHost, 'Pick another version if the site needs it. You can change it later on the Protection tab.');
    verRow.hidden = true;
    form.appendChild(verRow);
    var phpVers = [];
    J.get('/api/v1/components').then(function (j) {
      phpVers = ((j && j.components) || []).filter(function (c) { return /^php\d\.\d$/.test(c.id) && c.installed; }).map(function (c) { return c.id.slice(3); }).sort().reverse();
      if (phpVers.length > 1) {
        verHost.textContent = '';
        verPick = J.select(verHost, { options: [{ value: 'default', label: 'Default' }].concat(phpVers.map(function (v) { return { value: v, label: 'PHP ' + v }; })), value: 'default', label: 'PHP version' });
        refresh();
      }
    });

    var wp = window.JJWP.fields(form);

    var msg = el('div', 'jj-dmsg');
    msg.setAttribute('role', 'alert');
    var go = el('button', 'fm-btn fm-primary jj-addgo', 'Add website');
    go.type = 'submit';
    form.appendChild(msg);
    form.appendChild(go);

    var close = el('button', 'jj-dclose');
    close.type = 'button';
    close.setAttribute('aria-label', 'Close');
    close.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    close.addEventListener('click', function () { dlg.close(); });

    function refresh() {
      KINDS.forEach(function (k, i) {
        segBtns[i].classList.toggle('on', k[0] === kind);
        segBtns[i].setAttribute('aria-checked', k[0] === kind ? 'true' : 'false');
        if (k[0] === kind) { kindHint.textContent = k[2]; }
      });
      portRow.hidden = !(kind === 'proxy' || kind === 'app');
      runtimeRow.hidden = kind !== 'app';
      var rt = runtimePick.value();
      entryRow.hidden = !(kind === 'app' && (rt === 'node' || rt === 'python'));
      entryRow.querySelector('label').textContent = rt === 'python' ? 'WSGI app' : 'Start file';
      entry.placeholder = rt === 'python' ? 'app.wsgi:application' : 'server.js';
      entryHint.textContent = rt === 'python' ? 'module:callable, for example app.wsgi:application (app/wsgi.py, the name application). Install Python from Components first; packages come from the distribution only.' : 'The file Node.js runs, for example server.js.';
      upsRow.hidden = kind !== 'balance';
      lbRow.hidden = kind !== 'balance';
      verRow.hidden = !((kind === 'php' || kind === 'wordpress') && phpVers.length > 1);
      wp.show(kind === 'wordpress');
      go.textContent = kind === 'wordpress' ? 'Create WordPress site' : 'Add website';
    }
    refresh();

    function body() {
      var b = { domain: domain.value.trim().toLowerCase(), kind: kind, port: 0 };
      if (kind === 'balance') {
        var lines = ups.value.split('\n').map(function (x) { return x.trim(); }).filter(Boolean);
        var weights = [], any = false;
        b.upstreams = lines.map(function (x) {
          var f = x.split(/\s+/), w = f.length > 1 ? parseInt(f[1], 10) : 1;
          if (f.length > 1) { any = true; }
          weights.push(w);
          return f[0];
        });
        if (any) { b.weights = weights; }
        b.lb = lbPick.value();
      }
      if (kind === 'php' && phpVers.length > 1 && verPick.value() !== 'default') { b.php_version = verPick.value(); }
      if (kind === 'proxy' || kind === 'app') { b.port = parseInt(port.value, 10) || 0; }
      if (kind === 'app') {
        b.runtime = runtimePick.value();
        b.entry = runtimePick.value() === 'node' || runtimePick.value() === 'python' ? entry.value.trim() : '';
      }
      return b;
    }

    form.addEventListener('submit', function (e) {
      e.preventDefault();
      if (!domain.value.trim()) { msg.textContent = 'Type the domain first.'; domain.focus(); return; }
      if (kind === 'wordpress') { return createWordPress(); }
      go.disabled = true;
      msg.textContent = '';
      var b = body();
      J.withCode(function () { return J.post('/api/v1/sites', b); }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the website.'); }
        dlg.close();
        J.go('/sites/' + encodeURIComponent(b.domain));
      }).catch(function (err) {
        if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
        go.disabled = false;
      });
    });

    function createWordPress() {
      var problem = wp.check();
      if (problem) { msg.textContent = problem; return; }
      var d = domain.value.trim().toLowerCase(), vals = wp.values(), made = false;
      go.disabled = true; msg.textContent = '';
      go.textContent = 'Creating the site…';
      J.withCode(function () { return J.post('/api/v1/sites', phpVers.length > 1 && verPick.value() !== 'default' ? { domain: d, kind: 'php', port: 0, php_version: verPick.value() } : { domain: d, kind: 'php', port: 0 }); }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the website.'); }
        made = true;
        go.textContent = 'Installing WordPress…';
        return window.JJWP.install(d, vals);
      }).then(function () {
        dlg.removeChild(form);
        dlg.appendChild(window.JJWP.ready(d, vals, function () { dlg.close(); J.go('/sites/' + encodeURIComponent(d)); }));
        dlg.addEventListener('close', function () { if (window.JJSitesReload) { window.JJSitesReload(); } });
      }).catch(function (err) {
        var gone = made ? window.JJWP.removeSite(d) : Promise.resolve();
        return gone.then(function () {
          if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
          go.disabled = false; go.textContent = 'Create WordPress site';
        });
      });
    }

    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    dlg.appendChild(close);
    dlg.appendChild(form);
    document.body.appendChild(dlg);
    dlg.showModal();
    domain.focus();
  }

  window.JJAddSite = { open: open };

  // The "Add website" button and the old /sites/new address both open the dialog.
  var link = document.querySelector('a[href="/sites/new"]');
  if (link) { link.addEventListener('click', function (e) { e.preventDefault(); open(); }); }
  if (new URLSearchParams(window.location.search).get('new')) {
    history.replaceState({ jj: 1 }, '', '/sites');
    open();
  }
})();
