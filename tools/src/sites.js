(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sites');
  var tints = ['utbjekj', 'u1iz9v7i', 'u1mhc7zy', 'u182siiu', 'u150nlby', 'umrnsb2'];
  var pending = null;

  function row(s, i) {
    var r = J.el('div', 'u17z4wwy');
    var who = J.el('div', 'uai4ie8');
    who.appendChild(J.el('span', 'd ' + tints[i % tints.length], s.domain.slice(0, 2).toUpperCase()));
    who.appendChild(J.el('span', 'u1xdihk0', s.domain));
    r.appendChild(who);
    r.appendChild(J.el('span', 'm u1tur5bh', s.kind === 'proxy' ? 'Proxy :' + s.port + ' · Caddy' : 'Static · Caddy'));
    var ssl = J.el('span', 'ue1ce9j');
    ssl.appendChild(J.el('span', 'u1bi1dwl', 'Automatic'));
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
    if (s.kind === 'static') { act.appendChild(depLink); }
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
      render(j.sites || []);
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
