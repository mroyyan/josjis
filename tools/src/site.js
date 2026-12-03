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
      if (s.releases) {
        rows.push(['Code', 'comes from deploys (release mode): ' + (s.release ? 'release ' + s.release + ' is live' : 'no release yet') + '; the site writes only data/']);
      } else {
        rows.push(['WordPress cron', s.wpcron ? 'from a systemd timer' : 'on page loads']);
        rows.push(['Code', s.readonly_code ? 'read-only for the site' : 'writable by the site']);
      }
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
      var cn = s.cert_names || [];
      var missing = [s.domain].concat(s.aliases || [], s.redirects || []).filter(function (h) {
        var i = h.indexOf('.');
        return cn.indexOf(h) < 0 && !(i > 0 && h.indexOf('.', i + 1) > 0 && cn.indexOf('*' + h.slice(i)) >= 0);
      });
      if (missing.length) {
        add(actionRow('HTTPS', 'The certificate does not cover ' + missing.join(', ') + ' yet. Until it is renewed with all names they redirect to ' + s.domain + '.', 'Renew certificate', function () { Ops.enableTLS(s, reload); }));
      }
    }
    if (server && (s.tls || server === 'caddy')) {
      add(actionRow('Certificate', s.cert_source === 'custom' ? 'An uploaded certificate. Replace it before it expires, or go back to automatic ones.' : 'See when it expires, or use a certificate of your own.', 'Certificates', function () { J.go('/certificates'); }));
    }
    if (s.kind === 'php' && s.releases) {
      add(actionRow('Deployments', 'Code comes from deploys: offer a build from CI or deploy a branch with vendor/ committed. The previous release is kept for rollback.', 'Deployments', function () { J.go('/sites/' + encodeURIComponent(s.domain) + '/deployments'); }));
    }
    if (s.kind === 'php' && !s.releases) {
      add(actionRow('WordPress', 'Downloads and checks WordPress, creates its database and writes the configuration.', 'Install WordPress', function () { Ops.installWordPress(s, reload); }));
      if (window.JJApps) {
        add(actionRow('Joomla', 'Installs the pinned Joomla release into this empty site, with its database and your admin account. Needs PHP 8.3 or newer.', 'Install Joomla', function () { window.JJApps.install(s, 'joomla', reload); }));
        add(actionRow('Nextcloud', 'Installs the pinned Nextcloud release into this empty site, with its database, a data folder outside the web root, its web server rules and your admin account. Needs PHP 8.3 or newer and about 512 MB of free memory.', 'Install Nextcloud', function () { window.JJApps.install(s, 'nextcloud', reload); }));
      }
    }
    if (s.kind === 'proxy' && window.JJApps) {
      add(actionRow('n8n', 'Runs the pinned n8n Docker image behind this site, on 127.0.0.1 at port ' + s.port + ' only, with its own data volume and your owner account. Needs Docker from Components.', 'Install n8n', function () { window.JJApps.install(s, 'n8n', reload); }));
    }
    if (s.kind === 'app') {
      add(actionRow('Restart', 'Restarts the application service. It is unavailable for a moment.', 'Restart app', function () { Ops.restartApp(s); }));
    }
    if (!any) { todo.appendChild(J.el('div', 'jj-empty', 'Nothing to do here right now. Environment, deployments, files and protection are in the tabs above.')); }
    right.appendChild(todo);

    var danger = card('Remove');
    danger.appendChild(actionRow('Remove this site', 'Takes it off the web server. Its files are kept.', 'Remove site', function () { Ops.confirmRemove(s); }, true));
    right.appendChild(danger);

    var leftCol = J.el('div', 'jj-col');
    leftCol.appendChild(left);
    if (s.kind !== 'balance') { leftCol.appendChild(trafficCard(s)); leftCol.appendChild(logsCard(s)); }
    box.appendChild(leftCol);
    box.appendChild(right);
  }

  // ---- Traffic and logs of the site, from its web server's log ----------------
  var SVGNS = 'http://www.w3.org/2000/svg';
  function bytes(n) {
    var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)) + ' ' + u[i];
  }
  function chart(j) {
    var W = 480, H = 110, n = j.buckets.length, max = Math.max.apply(null, j.buckets.map(function (b) { return b.n; }).concat([1]));
    var svg = document.createElementNS(SVGNS, 'svg');
    svg.setAttribute('class', 'jj-reqchart'); svg.setAttribute('viewBox', '0 0 ' + W + ' ' + H); svg.setAttribute('preserveAspectRatio', 'none');
    svg.setAttribute('role', 'img'); svg.setAttribute('aria-label', 'Requests per hour');
    var bw = W / n, gap = n > 48 ? 0.5 : 1.5;
    j.buckets.forEach(function (b, i) {
      if (b.t < j.from) { return; }
      var h = Math.max(b.n ? 3 : 0, (b.n / max) * (H - 6));
      var r = document.createElementNS(SVGNS, 'rect');
      r.setAttribute('x', (i * bw + gap).toFixed(1)); r.setAttribute('y', (H - h).toFixed(1));
      r.setAttribute('width', Math.max(1, bw - 2 * gap).toFixed(1)); r.setAttribute('height', h.toFixed(1)); r.setAttribute('rx', n > 48 ? '1' : '3');
      r.setAttribute('class', b.e ? 'jj-reqbar err' : 'jj-reqbar');
      var tt = document.createElementNS(SVGNS, 'title');
      tt.textContent = new Date(b.t * 1000).toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' }) + ': ' + b.n + ' requests' + (b.e ? ', ' + b.e + ' errors' : '');
      r.appendChild(tt); svg.appendChild(r);
    });
    return svg;
  }
  function list(title, rows) {
    var c = J.el('div', 'jj-toplist');
    c.appendChild(J.el('div', 'jj-toptitle', title));
    if (!rows.length) { c.appendChild(J.el('div', 'jj-fhint', 'Nothing yet.')); }
    rows.slice(0, 6).forEach(function (r) {
      var row = J.el('div', 'jj-toprow');
      row.appendChild(J.el('span', 'jj-topkey', r.key || '(none)'));
      row.appendChild(J.el('span', 'jj-topn', r.n.toLocaleString()));
      c.appendChild(row);
    });
    return c;
  }

  function trafficCard(s) {
    var c = card('Traffic');
    var tabs = J.el('div', 'jj-permfilters jj-trafficperiod');
    var body = J.el('div', 'jj-trafficbody');
    var hours = 24;
    function draw() {
      body.textContent = '';
      body.appendChild(J.el('div', 'jj-fhint', 'Loading…'));
      J.get('/api/v1/sites/' + encodeURIComponent(s.domain) + '/stats?hours=' + hours).then(function (j) {
        body.textContent = '';
        if (!j || j.error) { body.appendChild(J.el('div', 'jj-empty', 'Could not read the traffic.')); return; }
        if (!j.recorded) { body.appendChild(J.el('div', 'jj-empty', 'No requests recorded yet. They appear here once the site has had visitors.')); return; }
        var nums = J.el('div', 'jj-trafficnums');
        [['Requests', j.total.toLocaleString()], ['Errors (5xx)', String(j.status['5xx'])], ['Not found etc. (4xx)', String(j.status['4xx'])], ['Data sent', bytes(j.bytes)]].forEach(function (x) {
          var n = J.el('div', 'jj-trafficnum'); n.appendChild(J.el('div', 'jj-trafficval', x[1])); n.appendChild(J.el('div', 'jj-fhint', x[0])); nums.appendChild(n);
        });
        body.appendChild(nums);
        body.appendChild(chart(j));
        if (j.from > j.buckets[0].t) { body.appendChild(J.el('div', 'jj-reqnote', 'Counted from ' + new Date(j.from * 1000).toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' }) + ': the log is longer than what is read.')); }
        var lists = J.el('div', 'jj-toplists');
        lists.appendChild(list('Busiest pages', j.top_paths || []));
        lists.appendChild(list('Most requests from', j.top_ips || []));
        body.appendChild(lists);
      });
    }
    [[24, 'Last 24 hours'], [168, 'Last 7 days']].forEach(function (p) {
      var b = J.el('button', 'jj-permfilter' + (p[0] === hours ? ' on' : ''), p[1]); b.type = 'button';
      b.addEventListener('click', function () { hours = p[0]; Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); }); draw(); });
      tabs.appendChild(b);
    });
    c.appendChild(tabs); c.appendChild(body);
    draw();
    return c;
  }

  function logsCard(s) {
    var c = card('Recent requests');
    var tabs = J.el('div', 'jj-permfilters jj-trafficperiod');
    var pre = J.el('pre', 'jj-logbox jj-sitelog', 'Loading…');
    var kind = 'access';
    function draw() {
      J.get('/api/v1/sites/' + encodeURIComponent(s.domain) + '/logs?kind=' + kind + '&lines=100').then(function (j) {
        if (!j || j.error) { pre.textContent = 'Could not read the log.'; return; }
        if (j.available === false) { pre.textContent = 'This web server keeps no separate error log for a site.'; return; }
        pre.textContent = (j.lines || []).join('\n') || 'Nothing has been logged yet.';
        pre.scrollTop = pre.scrollHeight;
      });
    }
    [['access', 'Requests'], ['error', 'Errors']].forEach(function (p) {
      var b = J.el('button', 'jj-permfilter' + (p[0] === kind ? ' on' : ''), p[1]); b.type = 'button';
      b.addEventListener('click', function () { kind = p[0]; Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); }); draw(); });
      tabs.appendChild(b);
    });
    var refresh = J.el('button', 'fm-btn fm-small', 'Refresh'); refresh.type = 'button'; refresh.addEventListener('click', draw);
    var bar = J.el('div', 'jj-logbar'); bar.appendChild(tabs); bar.appendChild(refresh);
    c.appendChild(bar); c.appendChild(pre);
    draw();
    return c;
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
