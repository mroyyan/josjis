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
    r.appendChild(J.el('span', 'm u1tur5bh', s.kind === 'proxy' ? 'Proxy :' + s.port + ' · Caddy' : s.kind === 'php' ? 'PHP · Caddy' : s.kind === 'app' ? 'App · ' + (s.runtime === 'node' ? 'Node.js' : 'Go') + ' :' + s.port : 'Static · Caddy'));
    var ssl = J.el('span', 'ue1ce9j');
    ssl.appendChild(J.el('span', 'u1bi1dwl', server === 'caddy' ? 'Automatic' : s.tls ? 'HTTPS' : 'HTTP only'));
    r.appendChild(ssl);
    r.appendChild(J.el('span', 'u2sxylw', '–'));
    var st = J.el('span', 'u15wp71i');
    st.appendChild(J.el('span', 'ucubldv'));
    st.appendChild(document.createTextNode('Configured'));
    r.appendChild(st);
    var act = J.el('span', 'u9k859r');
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
      act.appendChild(tb);
    }
    if (s.kind === 'php' || s.kind === 'app') {
      var prot = J.el('a', 'u1dypf0i envlink', 'Protect');
      prot.href = '/sites/' + encodeURIComponent(s.domain) + '/protect';
      prot.setAttribute('aria-label', 'Protection settings of ' + s.domain);
      act.appendChild(prot);
    }
    if (s.kind === 'static' || s.kind === 'app') { act.appendChild(depLink); }
    if (s.kind === 'app') {
      var rs = J.el('button', 'u1dypf0i envlink iconbtn', 'Restart');
      rs.type = 'button';
      rs.setAttribute('aria-label', 'Restart ' + s.domain);
      rs.addEventListener('click', function () {
        var c = window.prompt('Restart ' + s.domain + '. Enter the current code from your authenticator app:');
        if (!c) { return; }
        J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/app/restart').then(function (r) {
          window.alert(r.status === 200 ? 'Restarted.' : (r.data.error || 'Could not restart.'));
        });
      });
      act.appendChild(rs);
    }
    if (s.kind === 'php') {
      var wpBtn = J.el('button', 'u1dypf0i envlink iconbtn', 'WordPress');
      wpBtn.type = 'button';
      wpBtn.setAttribute('aria-label', 'Install WordPress on ' + s.domain);
      wpBtn.addEventListener('click', function () { installWordPress(s); });
      act.appendChild(wpBtn);
    }
    act.appendChild(envLink);
    var del = J.el('button', 'u1dypf0i iconbtn', '×');
    del.type = 'button';
    del.setAttribute('aria-label', 'Remove ' + s.domain);
    del.addEventListener('click', function () { confirmRemove(s); });
    act.appendChild(del);
    r.appendChild(act);
    return r;
  }

  function render(sites) {
    box.textContent = '';
    document.getElementById('n-sites').textContent = String(sites.length);
    document.getElementById('n-proxy').textContent = String(sites.filter(function (s) { return s.kind === 'proxy'; }).length);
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
