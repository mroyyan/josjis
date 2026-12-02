// The overview page of one website: what it is and how it is set up, what can
// be done to it, and (in the frame from sitenav.js) tabs to its other pages.
(function () {
  'use strict';
  var J = window.JJ, Ops = window.JJSite;
  var m = /^\/sites\/([^/]+)$/.exec(window.location.pathname);
  var box = document.getElementById('overview');
  if (!m || !box) { return; }
  var domain = decodeURIComponent(m[1]);
  document.title = 'Josjis · ' + domain;

  function card(title, hint) {
    var c = J.el('section', 'jj-card');
    var h = J.el('div', 'jj-card-head');
    h.appendChild(J.el('h2', 'd jj-card-title', title));
    if (hint) { h.appendChild(J.el('span', 'jj-card-hint', hint)); }
    c.appendChild(h);
    return c;
  }

  function actionRow(title, text, label, onClick, danger) {
    var r = J.el('div', 'jj-act');
    var t = J.el('div', 'jj-act-text');
    t.appendChild(J.el('div', 'jj-act-title', title));
    t.appendChild(J.el('div', 'jj-act-sub', text));
    r.appendChild(t);
    var b = J.el('button', 'envlink iconbtn' + (danger ? ' jj-danger' : ''), label);
    b.type = 'button';
    b.addEventListener('click', onClick);
    r.appendChild(b);
    return r;
  }

  function render(s, server) {
    box.textContent = '';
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
      : s.tls ? 'Enabled. The certificate renews itself.'
      : 'Disabled. The site is served over HTTP only. Point the domain at this server, then turn HTTPS on.';
    rows.push(['HTTPS', https]);
    if ((s.aliases || []).length) { rows.push(['Also serves', s.aliases.join(', ')]); }
    if ((s.redirects || []).length) { rows.push(['Redirects to this site', s.redirects.join(', ')]); }
    if (s.kind === 'php') {
      rows.push(['PHP isolation', s.isolation === 'service' ? 'its own PHP service' : s.isolation === 'pool' ? 'its own PHP pool' : 'shared pool']);
      rows.push(['PHP functions', s.allow_exec ? 'program execution allowed' : 'program execution blocked']);
      rows.push(['WordPress cron', s.wpcron ? 'from a systemd timer' : 'on page loads']);
      rows.push(['Code', s.readonly_code ? 'read-only for the site' : 'writable by the site']);
    }
    if (s.egress) { rows.push(['Outgoing network', { smtp: 'mail and web only', strict: 'web only', off: 'unlimited' }[s.egress] || s.egress]); }
    rows.push(['State', s.isolated ? 'Isolated: offline for maintenance' : 'Online']);

    var left = card('Details');
    var dl = J.el('dl', 'jj-dl');
    rows.forEach(function (r) { dl.appendChild(J.el('dt', '', r[0])); dl.appendChild(J.el('dd', '', r[1])); });
    left.appendChild(dl);

    var right = J.el('div', 'jj-col');
    var todo = card('Actions');
    var any = false;
    function add(el) { todo.appendChild(el); any = true; }
    if (server && server !== 'caddy' && !s.tls) {
      add(actionRow('HTTPS', 'A free certificate from Let\'s Encrypt. The domain must already point at this server.', 'Turn on HTTPS', function () { Ops.enableTLS(s, reload); }));
    }
    {
      add(actionRow('Domain names', 'Other names for this site: aliases that show it, and names that redirect to it (www to the bare domain, an old domain to the new one).', 'Edit names', function () { Ops.editHosts(s, reload); }));
    }
    if (server && server !== 'caddy' && s.tls) {
      var missing = [s.domain].concat(s.aliases || [], s.redirects || []).filter(function (h) { return (s.cert_names || []).indexOf(h) < 0; });
      if (missing.length) {
        add(actionRow('HTTPS', 'The certificate does not cover ' + missing.join(', ') + ' yet. Until it is renewed with all names they redirect to ' + s.domain + '.', 'Renew certificate', function () { Ops.enableTLS(s, reload); }));
      }
    }
    if (s.kind === 'php') {
      add(actionRow('WordPress', 'Downloads and checks WordPress, creates its database and writes the configuration.', 'Install WordPress', function () { Ops.installWordPress(s, reload); }));
    }
    if (s.kind === 'app') {
      add(actionRow('Restart', 'Restarts the application service. It is unavailable for a moment.', 'Restart app', function () { Ops.restartApp(s); }));
    }
    if (!any) { todo.appendChild(J.el('div', 'jj-empty', 'Nothing to do here right now. Environment, deployments, files and protection are in the tabs above.')); }
    right.appendChild(todo);

    var danger = card('Remove');
    danger.appendChild(actionRow('Remove this site', 'Takes it off the web server. Its files are kept.', 'Remove site', function () { Ops.confirmRemove(s); }, true));
    right.appendChild(danger);

    box.appendChild(left);
    box.appendChild(right);
  }

  function reload() { load(); }
  function load() {
    J.get('/api/v1/sites').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(J.el('div', 'jj-empty', 'Could not load this website. Is the agent running?')); return; }
      var s = (j.sites || []).filter(function (x) { return x.domain === domain; })[0];
      if (!s) { box.textContent = ''; box.appendChild(J.el('div', 'jj-empty', 'There is no website called ' + domain + '.')); return; }
      render(s, j.webserver || '');
    });
  }
  load();
})();
