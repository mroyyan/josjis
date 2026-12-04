// "Add website" as a dialog over the list of websites.
(function () {
  'use strict';
  var J = window.JJ;

  // What the person wants to run. Each choice is one site kind plus, for some, what
  // is done right after the site exists (release mode for a framework, a one-click app).
  var CHOICES = [
    { g: 'Websites', id: 'static', name: 'Static website', kind: 'static', icons: ['html5'], hint: 'HTML, CSS and JavaScript files. Upload them in the Files tab, or deploy from Git.' },
    { g: 'Websites', id: 'php', name: 'PHP website', icons: ['php'], kind: 'php', hint: 'A folder for a PHP site with its own PHP service.' },
    { g: 'Websites', id: 'wordpress', name: 'WordPress', icons: ['wordpress'], kind: 'wordpress', hint: 'A ready WordPress: its own PHP service and database are made and set up for you, with the admin account below.' },
    { g: 'Websites', id: 'laravel', name: 'Laravel', icons: ['laravel'], kind: 'php', preset: 'laravel', web: 'public', hint: 'A PHP site that takes builds from CI or Git into releases (Laravel preset: the public folder is served, storage and .env are kept between releases). You add the code after the site is made.' },
    { g: 'Websites', id: 'symfony', name: 'Symfony or another framework', icons: ['symfony'], kind: 'php', preset: 'front-controller', web: 'public', hint: 'A PHP site that takes builds from CI or Git into releases, served through one front controller in the public folder. You add the code after the site is made.' },
    { g: 'Ready-made apps', id: 'nextcloud', name: 'Nextcloud', icons: ['nextcloud'], kind: 'php', app: 'nextcloud', hint: 'Your own cloud storage. Next you set the admin account; the pinned release is downloaded and checked, with its own database. Needs about 512 MB of free memory.' },
    { g: 'Ready-made apps', id: 'joomla', name: 'Joomla', icons: ['joomla'], kind: 'php', app: 'joomla', hint: 'A content management system. Next you set the admin account; the pinned release is downloaded and checked, with its own database.' },
    { g: 'Ready-made apps', id: 'n8n', name: 'n8n', icons: ['n8n'], kind: 'proxy', app: 'n8n', port: '5678', hint: 'Workflow automation in a Docker container behind this domain. Needs Docker (Components) and about 640 MB of free memory. Next you set the owner account.' },
    { g: 'Your own program', id: 'app-go', name: 'Go app', icons: ['go'], kind: 'app', runtime: 'go', hint: 'Runs your Go program (the file named app) as a service and sends the domain to it.' },
    { g: 'Your own program', id: 'app-node', name: 'Node.js app', icons: ['nodedotjs'], kind: 'app', runtime: 'node', hint: 'Runs your Node.js application as a service and sends the domain to it. Install Node.js from Components first.' },
    { g: 'Your own program', id: 'app-python', name: 'Python app', icons: ['python'], kind: 'app', runtime: 'python', hint: 'Runs your Python WSGI application with Gunicorn as a service and sends the domain to it. Install Python from Components first.' },
    { g: 'Your own program', id: 'proxy', name: 'Proxy to a port', icons: ['@proxy'], kind: 'proxy', hint: 'Sends the domain to a program that already listens on this server.' },
    { g: 'Your own program', id: 'balance', name: 'Balance servers', icons: ['@balance'], kind: 'balance', hint: 'Shares the domain between two or more servers.' }
  ];

  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function row(label, node, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    return r;
  }

  var STEP_NAMES = ['Category', 'Type', 'Details', 'Account'];
  // The first grid: what kind of thing, before which one.
  var CATEGORIES = [
    { g: 'Websites', name: 'Websites', hint: 'Static pages, PHP, WordPress, or a framework such as Laravel.', icons: ['html5', 'php', 'wordpress'] },
    { g: 'Ready-made apps', name: 'Ready-made apps', hint: 'Nextcloud, Joomla or n8n, installed for you with an admin account.', icons: ['nextcloud', 'joomla', 'n8n'] },
    { g: 'Your own program', name: 'Your own program', hint: 'A Go, Node.js or Python app, a proxy to a port, or servers behind one domain.', icons: ['go', 'nodedotjs', 'python'] }
  ];

  function open() {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-addsite';
    dlg.setAttribute('aria-labelledby', 'jj-as-title');
    var form = el('form');
    form.noValidate = true;
    var trail = el('ol', 'jj-steps');
    form.appendChild(trail);
    var title = el('h2', 'd jj-dtitle', 'What do you want to add?');
    title.id = 'jj-as-title';
    form.appendChild(title);

    var category = null, choice = null, kind = 'static', step = 1, busy = false;

    // Step 1: the category. A click goes on to the next step.
    var cats = el('div', 'jj-cats');
    CATEGORIES.forEach(function (c) {
      var b = el('button', 'jj-cat');
      b.type = 'button';
      var ico = el('span', 'jj-catico');
      c.icons.forEach(function (n) { ico.appendChild(J.mark(n, 38)); });
      b.appendChild(ico);
      b.appendChild(el('span', 'jj-catnm', c.name));
      b.appendChild(el('span', 'jj-cathint', c.hint));
      b.addEventListener('click', function () { category = c.g; buildTiles(); go(1); });
      cats.appendChild(b);
    });
    form.appendChild(cats);

    // Step 2: which one in that category.
    var tiles = el('div', 'jj-wiztiles');
    form.appendChild(tiles);
    function buildTiles() {
      tiles.textContent = '';
      CHOICES.filter(function (c) { return c.g === category; }).forEach(function (c) {
        var b = el('button', 'jj-wiztile');
        b.type = 'button';
        var ico = el('span', 'jj-wiztileico');
        c.icons.forEach(function (n) { ico.appendChild(n.charAt(0) === '@' ? J.plain(n.slice(1), 36) : J.mark(n, c.icons.length > 1 ? 26 : 40)); });
        b.appendChild(ico);
        b.appendChild(el('span', 'jj-wiztilenm', c.name));
        b.addEventListener('click', function () { choose(c); go(1); });
        tiles.appendChild(b);
      });
    }

    // Step 2: the details of that choice.
    var s2 = el('div');
    var kindHint = el('div', 'jj-fhint jj-choicehint');
    s2.appendChild(kindHint);
    var domain = el('input', 'field');
    domain.placeholder = 'example.com'; domain.autocomplete = 'off'; domain.spellcheck = false; domain.autocapitalize = 'none';
    s2.appendChild(row('Domain', domain));

    var port = el('input', 'field');
    port.inputMode = 'numeric'; port.placeholder = '3000'; port.autocomplete = 'off';
    var portRow = row('Port it listens on (1024 to 65535)', port);
    s2.appendChild(portRow);

    var runtimeHost = el('div', 'scopes');
    var runtimePick = J.select(runtimeHost, { options: [{ value: 'go', label: 'Go (runs the file named app)' }, { value: 'node', label: 'Node.js' }, { value: 'python', label: 'Python (WSGI, with Gunicorn)' }], value: 'go', label: 'Runtime' });
    var runtimeRow = row('Runtime', runtimeHost);
    s2.appendChild(runtimeRow);
    runtimeHost.addEventListener('change', refresh);

    var entry = el('input', 'field');
    entry.placeholder = 'server.js'; entry.autocomplete = 'off'; entry.spellcheck = false;
    var entryRow = row('Start file', entry, 'The file Node.js runs, for example server.js.');
    var entryHint = entryRow.querySelector('.jj-fhint') || el('div', 'jj-fhint');
    s2.appendChild(entryRow);

    var ups = el('textarea', 'field jj-textarea');
    ups.rows = 3; ups.spellcheck = false;
    ups.placeholder = '10.0.0.2:3000\n10.0.0.3:3000 2';
    var upsRow = row('Servers', ups, 'One address:port per line, 2 to 8. A number after the address is its share of the traffic.');
    s2.appendChild(upsRow);

    var lbHost = el('div', 'scopes');
    var lbPick = J.select(lbHost, { options: [{ value: 'round_robin', label: 'Take turns' }, { value: 'least_conn', label: 'Least busy' }, { value: 'failover', label: 'First server, others as backup' }], value: 'round_robin', label: 'Balancing' });
    var lbRow = row('How to share traffic', lbHost);
    s2.appendChild(lbRow);

    var verHost = el('div', 'scopes');
    var verPick = J.select(verHost, { options: [{ value: 'default', label: 'Default' }], value: 'default', label: 'PHP version' });
    var verRow = row('PHP version', verHost, 'Pick another version if the site needs it. You can change it later on the Protection tab.');
    verRow.hidden = true;
    s2.appendChild(verRow);
    var phpVers = [];
    J.get('/api/v1/components').then(function (j) {
      phpVers = ((j && j.components) || []).filter(function (c) { return /^php\d\.\d$/.test(c.id) && c.installed; }).map(function (c) { return c.id.slice(3); }).sort().reverse();
      if (phpVers.length > 1) {
        verHost.textContent = '';
        verPick = J.select(verHost, { options: [{ value: 'default', label: 'Default' }].concat(phpVers.map(function (v) { return { value: v, label: 'PHP ' + v }; })), value: 'default', label: 'PHP version' });
        refresh();
      }
    });
    form.appendChild(s2);

    // Step 3: the admin account (WordPress and the ready-made apps).
    var s3 = el('div');
    var intro = el('p', 'jj-dtext');
    s3.appendChild(intro);
    var extraText = el('p', 'jj-dtext');
    s3.appendChild(extraText);
    var acct = window.JJWP.fields(s3);
    form.appendChild(s3);

    var msg = el('div', 'jj-dmsg');
    msg.setAttribute('role', 'alert');
    form.appendChild(msg);
    var nav = el('div', 'jj-stepnav');
    var backBtn = el('button', 'fm-btn', 'Back');
    backBtn.type = 'button';
    var next = el('button', 'fm-btn fm-primary jj-addgo', 'Next');
    next.type = 'submit';
    nav.appendChild(backBtn); nav.appendChild(next);
    form.appendChild(nav);

    var close = el('button', 'jj-dclose');
    close.type = 'button';
    close.setAttribute('aria-label', 'Close');
    close.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    close.addEventListener('click', function () { dlg.close(); });

    function total() { return choice && (choice.kind === 'wordpress' || choice.app) ? 4 : 3; }
    function lastLabel() {
      if (!choice) { return 'Next'; }
      if (choice.kind === 'wordpress') { return 'Create WordPress site'; }
      if (choice.app) { return 'Add website and install ' + choice.name; }
      return 'Add website';
    }

    function rtVal() { return choice && choice.runtime ? choice.runtime : runtimePick.value(); }

    function refresh() {
      kindHint.textContent = choice ? choice.hint : '';
      portRow.hidden = !(kind === 'proxy' || kind === 'app');
      runtimeRow.hidden = kind !== 'app' || !!(choice && choice.runtime);
      var rt = rtVal();
      entryRow.hidden = !(kind === 'app' && (rt === 'node' || rt === 'python'));
      entryRow.querySelector('label').textContent = rt === 'python' ? 'WSGI app' : 'Start file';
      entry.placeholder = rt === 'python' ? 'app.wsgi:application' : 'server.js';
      entryHint.textContent = rt === 'python' ? 'module:callable, for example app.wsgi:application (app/wsgi.py, the name application). Install Python from Components first; packages come from the distribution only.' : 'The file Node.js runs, for example server.js.';
      upsRow.hidden = kind !== 'balance';
      lbRow.hidden = kind !== 'balance';
      verRow.hidden = !((kind === 'php' || kind === 'wordpress') && phpVers.length > 1);
      paint();
    }

    function paint() {
      var n = total();
      trail.textContent = '';
      for (var i = 1; i <= n; i++) {
        var li = el('li', 'jj-step' + (i === step ? ' on' : (i < step ? ' done' : '')));
        if (i === step) { li.setAttribute('aria-current', 'step'); }
        li.appendChild(el('span', 'jj-stepn', String(i)));
        li.appendChild(el('span', 'jj-stepl', STEP_NAMES[i - 1]));
        trail.appendChild(li);
      }
      dlg.classList.toggle('jj-wide', step < 3);
      cats.hidden = step !== 1;
      tiles.hidden = step !== 2;
      s2.hidden = step !== 3;
      s3.hidden = step !== 4;
      nav.hidden = step === 1;
      next.hidden = step < 3;
      backBtn.hidden = step === 1;
      title.textContent = step === 1 ? 'What do you want to add?' : (step === 2 ? category : (step === 3 ? 'Add ' + choice.name : choice.name + ' account'));
      next.textContent = step < n ? 'Next' : lastLabel();
      next.disabled = busy;
      backBtn.disabled = busy;
    }

    function choose(c) {
      choice = c; kind = c.kind;
      if (c.port) { port.value = c.port; }
      // What step 3 says depends on the choice.
      var info = c.app && window.JJApps ? window.JJApps.info(c.app) : null;
      intro.textContent = info ? info.intro : 'WordPress is downloaded and checked, its database is created, and the admin account below is set before the site goes live, so nobody else can claim it.';
      extraText.textContent = info && info.extra ? info.extra : '';
      extraText.hidden = !extraText.textContent;
      if (info && info.noTitle) { acct.rows[0].querySelector('input').value = c.name; }
      acct.rows[0].hidden = !!(info && info.noTitle);
      refresh();
    }

    function go(delta) {
      msg.textContent = '';
      step = Math.max(1, Math.min(total(), step + delta));
      paint();
      if (step === 3) { domain.focus(); }
    }

    backBtn.addEventListener('click', function () { go(-1); });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      if (busy) { return; }
      if (step < 3) { return; }
      if (step === 3 && !domain.value.trim()) { msg.textContent = 'Type the domain first.'; domain.focus(); return; }
      if (step < total()) { go(1); return; }
      if (step === 4) {
        var problem = acct.check();
        if (problem) { msg.textContent = problem; return; }
      }
      create();
    });
    paint();

    function body() {
      var b = { domain: domain.value.trim().toLowerCase(), kind: kind === 'wordpress' ? 'php' : kind, port: 0 };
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
      if ((kind === 'php' || kind === 'wordpress') && phpVers.length > 1 && verPick.value() !== 'default') { b.php_version = verPick.value(); }
      if (kind === 'proxy' || kind === 'app') { b.port = parseInt(port.value, 10) || 0; }
      if (kind === 'app') {
        b.runtime = rtVal();
        b.entry = rtVal() === 'node' || rtVal() === 'python' ? entry.value.trim() : '';
      }
      return b;
    }

    function create() {
      var b = body(), made = false, wizardApp = kind === 'wordpress' || (choice && choice.app);
      busy = true; msg.textContent = ''; next.textContent = 'Creating the site…'; paint();
      next.textContent = 'Creating the site…';
      J.withCode(function () { return J.post('/api/v1/sites', b); }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the website.'); }
        made = true;
        if (kind === 'wordpress') {
          next.textContent = 'Installing WordPress…';
          var vals = acct.values();
          return window.JJWP.install(b.domain, vals).then(function () {
            return window.JJWP.ready(b.domain, vals, function () { dlg.close(); J.go('/sites/' + encodeURIComponent(b.domain)); });
          });
        }
        if (choice.app) {
          next.textContent = 'Installing ' + choice.name + '…';
          var v = acct.values();
          return window.JJApps.run(b.domain, choice.app, v).then(function () {
            return window.JJApps.ready({ domain: b.domain }, choice.app, v, function () { dlg.close(); J.go('/sites/' + encodeURIComponent(b.domain)); });
          });
        }
        if (choice.preset) {
          // The site exists now; a failure from here on is shown on its own page.
          return J.withCode(function () {
            return J.post('/api/v1/sites/' + encodeURIComponent(b.domain) + '/releases', { enabled: true, preset: choice.preset, web_dir: choice.web, links: [], health_path: '' });
          }).then(function (x) {
            dlg.close();
            J.go('/sites/' + encodeURIComponent(b.domain) + '/deployments');
            if (x.status !== 200) { J.toast('The site was made, but release mode did not turn on: ' + ((x.data && x.data.error) || 'try it on the Deployments tab.'), true); }
            return null;
          });
        }
        dlg.close();
        J.go('/sites/' + encodeURIComponent(b.domain));
        return null;
      }).then(function (view) {
        if (!view) { return; }
        dlg.removeChild(form);
        dlg.appendChild(view);
        dlg.addEventListener('close', function () { if (window.JJSitesReload) { window.JJSitesReload(); } });
      }).catch(function (err) {
        // A failed install leaves nothing behind.
        var gone = made && wizardApp ? window.JJWP.removeSite(b.domain) : Promise.resolve();
        return gone.then(function () {
          if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
          busy = false; paint();
        });
      });
    }

    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    dlg.appendChild(close);
    dlg.appendChild(form);
    document.body.appendChild(dlg);
    dlg.showModal();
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
