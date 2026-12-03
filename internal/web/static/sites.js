(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sites');
  var tints = ['u1nceoqx', 'u1bxzfmi', 'ubj9ee2', 'u1n7mywy', 'uhams7u', 'upp8rme'];
  var pending = null;

  var server = '';

  function row(s, i) {
    var r = J.el('div', 'uzcumaa');
    var who = J.el('div', 'uai4ie8');
    who.appendChild(J.el('span', 'd ' + tints[i % tints.length], s.domain.slice(0, 2).toUpperCase()));
    var nm = J.el('a', 'u86xm2j', s.domain);
    nm.href = '/sites/' + encodeURIComponent(s.domain);
    who.appendChild(nm);
    r.appendChild(who);
    // What the site is (a coloured label) and what serves it (a quiet second line).
    var KINDS = { static: 'Static', php: 'PHP', proxy: 'Proxy', app: 'App', balance: 'Balance' };
    var stack = J.el('span', 'jj-stack u1tur5bh');
    stack.appendChild(J.el('span', 'jj-kind jj-kind-' + s.kind, KINDS[s.kind] || s.kind));
    var detail = s.kind === 'proxy' ? 'port ' + s.port
      : s.kind === 'app' ? (s.runtime === 'node' ? 'Node.js' : 'Go') + ' on port ' + s.port
      : s.kind === 'balance' ? (s.upstreams || []).length + ' servers'
      : (server ? server.charAt(0).toUpperCase() + server.slice(1) : '');
    if (detail) { stack.appendChild(J.el('span', 'jj-stack-sub', detail)); }
    r.appendChild(stack);
    var ssl = J.el('span', 'ue1ce9j');
    var on = server === 'caddy' || s.tls;
    ssl.appendChild(J.el('span', 'jj-ssl ' + (on ? 'jj-ssl-on' : 'jj-ssl-off'), server === 'caddy' ? 'Automatic' : s.tls ? 'Enabled' : 'Disabled'));
    r.appendChild(ssl);
    r.appendChild(J.el('span', 'u1jo41il', '–'));
    var st = J.el('span', 'u15wp71i');
    st.appendChild(J.el('span', 'u1kdw91j'));
    st.appendChild(document.createTextNode('Configured'));
    r.appendChild(st);
    var act = J.el('span', 'u9k859r');
    var dt = J.el('button', 'u1rx2uyq jj-manage', 'Manage');
    dt.type = 'button';
    dt.setAttribute('aria-label', 'Manage ' + s.domain);
    dt.addEventListener('click', function () { J.go('/sites/' + encodeURIComponent(s.domain)); });
    act.appendChild(dt);
    r.appendChild(act);
    return r;
  }

  function render(sites) {
    box.textContent = '';
    document.getElementById('n-sites').textContent = String(sites.length);
    document.getElementById('n-proxy').textContent = String(sites.filter(function (s) { return s.kind === 'proxy'; }).length);
    var https = document.getElementById('n-https');
    if (https) { https.textContent = server === 'caddy' ? 'Automatic' : sites.filter(function (s) { return s.tls; }).length + ' of ' + sites.length; }
    document.getElementById('n-static').textContent = String(sites.filter(function (s) { return s.kind === 'static'; }).length);
    if (!sites.length) {
      box.textContent = '';
      J.listState(box, true);
      box.appendChild(J.emptyState('No websites yet', 'Add your first website. It shows up here once it exists.', { label: 'Add website', onClick: function () { if (window.JJAddSite) { window.JJAddSite.open(); } } }));
      return;
    }
    J.listState(box, false);
    J.paginate(box, sites, function (s, i) { return row(s, i); }, { rowHeight: 56 });
  }

  function load() {
    J.get('/api/v1/sites').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; J.listState(box, true); box.appendChild(J.emptyState('Websites could not be loaded', 'Is a web server installed and the agent running? Look at Components.', { label: 'Open Components', href: '/components' })); return; }
      server = j.webserver || '';
      render(j.sites || []);
    });
  }

  window.JJSitesReload = load;
  load();
})();
