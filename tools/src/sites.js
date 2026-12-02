(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sites');
  var tints = ['utbjekj', 'u1iz9v7i', 'u1mhc7zy', 'u182siiu', 'u150nlby', 'umrnsb2'];
  var pending = null;

  var server = '';

  function row(s, i) {
    var r = J.el('div', 'u17z4wwy');
    var who = J.el('div', 'uai4ie8');
    who.appendChild(J.el('span', 'd ' + tints[i % tints.length], s.domain.slice(0, 2).toUpperCase()));
    who.appendChild(J.el('span', 'u1xdihk0', s.domain));
    r.appendChild(who);
    r.appendChild(J.el('span', 'm u1tur5bh', (s.kind === 'proxy' ? 'Proxy :' + s.port : s.kind === 'php' ? 'PHP' : s.kind === 'app' ? 'App · ' + (s.runtime === 'node' ? 'Node.js' : 'Go') + ' :' + s.port : s.kind === 'balance' ? 'Balance · ' + (s.upstreams || []).length + ' servers' : 'Static') + (server ? ' · ' + server.charAt(0).toUpperCase() + server.slice(1) : '')));
    var ssl = J.el('span', 'ue1ce9j');
    ssl.appendChild(J.el('span', 'u1bi1dwl', server === 'caddy' ? 'Automatic' : s.tls ? 'HTTPS' : 'HTTP only'));
    r.appendChild(ssl);
    r.appendChild(J.el('span', 'u2sxylw', '–'));
    var st = J.el('span', 'u15wp71i');
    st.appendChild(J.el('span', 'ucubldv'));
    st.appendChild(document.createTextNode('Configured'));
    r.appendChild(st);
    var act = J.el('span', 'u9k859r');
    var dt = J.el('button', 'ui9za5t jj-manage', 'Manage');
    dt.type = 'button';
    dt.setAttribute('aria-label', 'Manage ' + s.domain);
    dt.addEventListener('click', function () { details(s); });
    act.appendChild(dt);
    r.appendChild(act);
    return r;
  }

  // Everything that can be done to a site, as buttons and links for its dialog.
  function actions(s) {
    var list = [];
    var envLink = J.el('a', 'u1dypf0i envlink', 'Env');
    envLink.href = '/sites/' + encodeURIComponent(s.domain) + '/env';
    envLink.setAttribute('aria-label', 'Environment variables of ' + s.domain);
    var depLink = J.el('a', 'u1dypf0i envlink', 'Deploy');
    depLink.href = '/sites/' + encodeURIComponent(s.domain) + '/deployments';
    depLink.setAttribute('aria-label', 'Deployments of ' + s.domain);
    if (server && server !== 'caddy' && !s.tls) {
      var tb = J.el('button', 'u1dypf0i envlink iconbtn', 'HTTPS');
      tb.type = 'button';
      tb.setAttribute('aria-label', 'Get an HTTPS certificate for ' + s.domain);
      tb.addEventListener('click', function () { enableTLS(s); });
      list.push(tb);
    }
    if (s.kind === 'php' || s.kind === 'app') {
      var prot = J.el('a', 'u1dypf0i envlink', 'Protect');
      prot.href = '/sites/' + encodeURIComponent(s.domain) + '/protect';
      prot.setAttribute('aria-label', 'Protection settings of ' + s.domain);
      list.push(prot);
    }
    if (s.kind === 'static' || s.kind === 'app') { list.push(depLink); }
    if (s.kind === 'app') {
      var rs = J.el('button', 'u1dypf0i envlink iconbtn', 'Restart');
      rs.type = 'button';
      rs.setAttribute('aria-label', 'Restart ' + s.domain);
      rs.addEventListener('click', function () {
        var c = window.prompt('Restart ' + s.domain + '. Enter the current code from your authenticator app:');
        if (!c) { return; }
        J.post('/api/v1/auth/reauth', { code: c.trim() }).then(function (a) {
          if (a.status !== 200) { window.alert('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); return; }
          return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/app/restart').then(function (r) {
            window.alert(r.status === 200 ? 'Restarted.' : (r.data.error || 'Could not restart.'));
          });
        });
      });
      list.push(rs);
    }
    if (s.kind === 'php') {
      var wpBtn = J.el('button', 'u1dypf0i envlink iconbtn', 'WordPress');
      wpBtn.type = 'button';
      wpBtn.setAttribute('aria-label', 'Install WordPress on ' + s.domain);
      wpBtn.addEventListener('click', function () { installWordPress(s); });
      list.push(wpBtn);
    }
    list.push(envLink);
    var del = J.el('button', 'u1dypf0i iconbtn', '×');
    del.type = 'button';
    del.setAttribute('aria-label', 'Remove ' + s.domain);
    del.addEventListener('click', function () { confirmRemove(s); });
    list.push(del);
    return list;
  }

  // Details: what this site is and how it is set up, in words, with the
  // places where it can be changed. Read-only.
  function details(s) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog';
    dlg.setAttribute('aria-label', 'Details of ' + s.domain);
    var web = server ? server.charAt(0).toUpperCase() + server.slice(1) : 'not chosen';
    var kinds = { static: 'Static files', php: 'PHP', proxy: 'Proxy to a local port', app: 'Application', balance: 'Shares traffic between servers' };
    var rows = [['Type', kinds[s.kind] || s.kind], ['Web server', web]];
    if (s.kind === 'proxy') { rows.push(['Forwards to', '127.0.0.1:' + s.port]); }
    if (s.kind === 'app') { rows.push(['Runs', (s.runtime === 'node' ? 'Node.js' : 'Go') + (s.entry ? ' (' + s.entry + ')' : '') + ' on port ' + s.port]); }
    if (s.kind === 'balance') {
      var ups = (s.upstreams || []).map(function (u, i) { var w = s.weights && s.weights[i] > 1 ? ' (share ' + s.weights[i] + ')' : ''; return u + w; });
      rows.push(['Servers', ups.join(', ')]);
      rows.push(['Shares by', { round_robin: 'turns', least_conn: 'fewest active requests', failover: 'first server, others as backup' }[s.lb] || s.lb]);
      rows.push(['Health check', s.health_path || '/']);
    }
    var https = server === 'caddy' ? 'Automatic. Caddy gets and renews the certificate once the domain points at this server.'
      : s.tls ? 'On. The certificate renews itself.'
      : 'Off. The site is served over HTTP only. Point the domain at this server, then use the HTTPS button below.';
    rows.push(['HTTPS', https]);
    if (s.kind === 'php') {
      rows.push(['PHP isolation', s.isolation === 'service' ? 'its own PHP service' : s.isolation === 'pool' ? 'its own PHP pool' : 'shared pool']);
      rows.push(['PHP functions', s.allow_exec ? 'program execution allowed' : 'program execution blocked']);
      rows.push(['WordPress cron', s.wpcron ? 'from a systemd timer' : 'on page loads']);
      rows.push(['Code', s.readonly_code ? 'read-only for the site' : 'writable by the site']);
    }
    if (s.egress) { rows.push(['Outgoing network', { smtp: 'mail and web only', strict: 'web only', off: 'unlimited' }[s.egress] || s.egress]); }
    rows.push(['State', s.isolated ? 'Isolated: offline for maintenance' : 'Online']);
    dlg.appendChild(J.el('h2', 'd jj-dtitle', s.domain));
    var dl = J.el('dl', 'jj-dl');
    rows.forEach(function (r) { dl.appendChild(J.el('dt', '', r[0])); dl.appendChild(J.el('dd', '', r[1])); });
    dlg.appendChild(dl);
    var foot = J.el('div', 'jj-dfoot');
    actions(s).forEach(function (el) {
      // The list's small round-button class (a fixed width) is not wanted here.
      el.className = (el.className.replace('u1dypf0i', '').trim() + ' envlink' + (el.textContent === '×' ? ' jj-danger' : '')).replace(/\s+/g, ' ');
      if (el.tagName === 'BUTTON') {
        if (el.textContent === '×') { el.textContent = 'Remove site'; }
        // Close the dialog first so that a prompt or a second dialog is not hidden behind it.
        el.addEventListener('click', function () { dlg.close(); });
      }
      foot.appendChild(el);
    });
    var close = J.el('button', 'envlink iconbtn jj-close', 'Close');
    close.type = 'button';
    close.addEventListener('click', function () { dlg.close(); });
    foot.appendChild(close);
    dlg.appendChild(foot);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    document.body.appendChild(dlg);
    if (dlg.showModal) { dlg.showModal(); } else { dlg.setAttribute('open', ''); }
  }

  function render(sites) {
    box.textContent = '';
    document.getElementById('n-sites').textContent = String(sites.length);
    document.getElementById('n-proxy').textContent = String(sites.filter(function (s) { return s.kind === 'proxy'; }).length);
    var https = document.getElementById('n-https');
    if (https) { https.textContent = server === 'caddy' ? 'Automatic' : sites.filter(function (s) { return s.tls; }).length + ' of ' + sites.length; }
    document.getElementById('n-static').textContent = String(sites.filter(function (s) { return s.kind === 'static'; }).length);
    if (!sites.length) {
      box.appendChild(J.el('div', 'u1qazhe3 empty', 'No websites yet. Add one to get started.'));
    }
    sites.forEach(function (s, i) { box.appendChild(row(s, i)); });
  }

  function load() {
    J.get('/api/v1/sites').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(J.el('div', 'u1qazhe3 empty', 'Could not load websites. Is Caddy installed and the agent running?')); return; }
      server = j.webserver || '';
      render(j.sites || []);
    });
  }

  function enableTLS(s) {
    var email = window.prompt('Contact email for Let\'s Encrypt (expiry notices are sent here):');
    if (!email) { return; }
    if (!window.confirm('Get a free certificate for ' + s.domain + ' from Let\'s Encrypt?\n\nBy continuing you accept the Let\'s Encrypt Subscriber Agreement (https://letsencrypt.org/repository/). The domain must already point at this server, with port 80 open.')) { return; }
    var c = window.prompt('Enter the current code from your authenticator app:');
    if (!c) { return; }
    J.post('/api/v1/auth/reauth', { code: c.trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/tls', { email: email.trim(), agree: true });
    }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
      return pollJob(r.data.job);
    }).then(function () { window.alert('HTTPS is on for ' + s.domain + '. Renewal is automatic.'); load(); })
      .catch(function (e) { window.alert(e.message); });
  }

  function installWordPress(s) {
    if (!window.confirm('Install WordPress on ' + s.domain + '? It downloads WordPress from wordpress.org, checks it, creates a MariaDB database and writes the configuration.')) { return; }
    var c = window.prompt('Enter the current code from your authenticator app:');
    if (!c) { return; }
    J.post('/api/v1/auth/reauth', { code: c.trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/wordpress');
    }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the installation.'); }
      return pollJob(r.data.job);
    }).then(function () {
      window.alert('WordPress is installed. Open https://' + s.domain + '/ and finish the setup right away: until then, anyone who reaches the site can claim it.');
    }).catch(function (e) { window.alert(e.message); });
  }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  function confirmRemove(s) {
    if (!window.confirm('Remove ' + s.domain + ' from the web server? Its files are kept.')) { return; }
    remove(s);
  }

  function remove(s, code) {
    var step = code ? J.post('/api/v1/auth/reauth', { code: code }) : Promise.resolve({ status: 200 });
    step.then(function (r) {
      if (r.status !== 200) { window.alert('That code was not accepted.'); return null; }
      return fetch('/api/v1/sites/' + encodeURIComponent(s.domain), {
        method: 'DELETE', credentials: 'same-origin',
        headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    }).then(function (r) {
      if (!r) { return; }
      if (r.status === 403 && r.data.code === 'reauth_required') {
        var c = window.prompt('Enter the current code from your authenticator app to remove ' + s.domain + ':');
        if (c) { remove(s, c.trim()); }
        return;
      }
      if (r.status !== 200) { window.alert(r.data.error || 'Could not remove the website.'); return; }
      load();
    });
  }

  load();
})();
