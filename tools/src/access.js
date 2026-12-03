// Access control and hardening of one website: password protection, address
// rules, a request rate limit, known scanners, security headers, the canonical
// host and hotlink protection. Every change is confirmed with the second factor.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/access$/.exec(window.location.pathname);
  var box = document.getElementById('access');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/access';
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var cur = null, busy = false;

  function api(method, path, body) {
    return fetch(path, { method: method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: body ? JSON.stringify(body) : undefined })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function secured(fn) { return J.confirm2FA().then(function () { return J.withCode(fn); }); }
  function fail(e, msg) {
    var text = e && e.message !== 'Cancelled.' ? e.message : '';
    if (msg) { msg.textContent = text; } else if (text) { J.toast(text, true); }
  }

  // The whole policy as it is now, with the values in over replacing it. Users
  // are sent by name; a password only for a user that is new or changes it.
  function payload(over) {
    var a = (cur && cur.access) || {};
    var p = {
      auth: a.auth ? { path: a.auth.path || '', users: (a.auth.users || []).map(function (u) { return { name: u.name }; }) } : null,
      ip: a.ip ? { path: a.ip.path || '', mode: a.ip.mode, list: (a.ip.list || []).slice() } : null,
      rate_limit: a.rate_limit || 0, block_bots: !!a.block_bots, hsts: a.hsts || '', hsts_subdomains: !!a.hsts_subdomains,
      frame_options: a.frame_options || '', nosniff: !!a.nosniff, referrer_policy: a.referrer_policy || '', csp: a.csp || '',
      canonical: a.canonical || '', hotlink: !!a.hotlink
    };
    Object.keys(over).forEach(function (k) { p[k] = over[k]; });
    return p;
  }

  // Sends the policy; resolves when it is in place, rejects with a readable error.
  function save(over, done) {
    if (busy) { return Promise.reject(new Error('Wait for the change that is being applied.')); }
    busy = true;
    return secured(function () { return api('PUT', base, payload(over)); }).then(function (r) {
      busy = false;
      if (r.status !== 200) { throw new Error(r.data.error || 'The change could not be applied.'); }
      cur = r.data;
      var need = r.data.needs_certificate || [];
      J.toast(need.length ? done + ' Renew the certificate on the Overview page so it covers ' + need.join(', ') + '.' : done);
      draw();
    }, function (e) { busy = false; throw e; });
  }

  function pick(host, options, value, label) { return J.select(host, { options: options, value: value, label: label }); }
  function onOff(v) { return v ? 'on' : 'off'; }
  var ONOFF = [{ value: 'off', label: 'Off' }, { value: 'on', label: 'On' }];

  function card(title, hint) { return J.card(title, hint); }
  function settingRow(c, title, help, options, value) {
    var r = el('div', 'jj-act jj-protset');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', title));
    t.appendChild(el('div', 'jj-act-sub', help));
    r.appendChild(t);
    var host = el('div', 'protpick jj-protpick');
    r.appendChild(host);
    c.appendChild(r);
    return { pick: pick(host, options, value, title), host: host, row: r };
  }
  // An apply bar whose button is on only when something changed.
  function applyBar(c, rows, run) {
    var bar = el('div', 'jj-applybar');
    bar.appendChild(el('span', 'jj-applyhint', 'Changes apply after you confirm with your authenticator code.'));
    var btn = el('button', 'fm-btn fm-primary', 'Apply changes');
    btn.type = 'button'; btn.disabled = true;
    var start = rows.map(function (x) { return x.pick.value(); });
    function check() {
      var changed = rows.some(function (x, i) { return x.pick.value() !== start[i]; });
      btn.disabled = !changed; bar.classList.toggle('on', changed);
    }
    rows.forEach(function (x) { x.host.addEventListener('change', check); });
    btn.addEventListener('click', function () {
      btn.disabled = true;
      run().catch(function (e) { fail(e); check(); });
    });
    bar.appendChild(btn);
    c.appendChild(bar);
    return check;
  }

  // ---- Password protection ---------------------------------------------------
  function userForm(existing) {
    J.modal(existing ? 'New password for ' + existing : 'Add a user', function (body, close) {
      function row(label, node, hint) {
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        body.appendChild(r);
      }
      var name = el('input', 'field'); name.placeholder = 'alice'; name.maxLength = 32; name.autocomplete = 'off'; name.spellcheck = false;
      if (!existing) { row('User name', name, 'Lower-case letters, digits, dots, dashes and underscores.'); }
      var pw = el('input', 'field'); pw.type = 'password'; pw.autocomplete = 'new-password'; pw.maxLength = 72;
      row('Password', pw, '12 to 72 characters. It is stored only as a hash and cannot be shown again.');
      var pw2 = el('input', 'field'); pw2.type = 'password'; pw2.autocomplete = 'new-password'; pw2.maxLength = 72;
      row('Repeat the password', pw2);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', existing ? 'Change password' : 'Add user'); go.type = 'button';
      go.addEventListener('click', function () {
        var n = existing || name.value.trim();
        msg.textContent = '';
        if (!/^[a-z0-9][a-z0-9._-]{0,31}$/.test(n)) { msg.textContent = 'The user name is not valid.'; return; }
        if (pw.value !== pw2.value) { msg.textContent = 'The two passwords differ.'; return; }
        if (pw.value.length < 12) { msg.textContent = 'The password needs at least 12 characters.'; return; }
        var a = (cur.access && cur.access.auth) || { path: '', users: [] };
        var users = (a.users || []).filter(function (u) { return u.name !== n; }).map(function (u) { return { name: u.name }; });
        if (!existing && users.length !== (a.users || []).length) { msg.textContent = 'That user already exists; change its password instead.'; return; }
        if (existing) { users = (a.users || []).map(function (u) { return u.name === n ? { name: n, password: pw.value } : { name: u.name }; }); } else { users.push({ name: n, password: pw.value }); }
        go.disabled = true;
        save({ auth: { path: a.path || '', users: users } }, existing ? 'The password is changed.' : 'The user is added.').then(function () {
          pw.value = pw2.value = ''; close();
        }).catch(function (e) { go.disabled = false; fail(e, msg); });
      });
      body.appendChild(go);
    });
  }

  function removeUser(n) {
    var a = cur.access.auth;
    var users = a.users.filter(function (u) { return u.name !== n; }).map(function (u) { return { name: u.name }; });
    var last = !users.length;
    J.modal(last ? 'Remove the password protection?' : 'Remove ' + n + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', last ? n + ' is the only user. Removing it opens the site to everyone again.' : n + ' can no longer sign in to the protected part of the site.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', last ? 'Remove protection' : 'Remove user'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        save({ auth: last ? null : { path: a.path || '', users: users } }, last ? 'The password protection is off.' : 'The user is removed.').then(close).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }

  function pathForm() {
    var a = cur.access.auth;
    J.modal('What to protect', function (body, close) {
      var host = el('div', 'scopes');
      var scope = pick(host, [{ value: 'site', label: 'The whole site' }, { value: 'path', label: 'One folder or path' }], a.path ? 'path' : 'site', 'What to protect');
      var r1 = el('div', 'jj-frow'); r1.appendChild(el('label', 'jj-flabel', 'Protect')); r1.appendChild(host); body.appendChild(r1);
      var p = el('input', 'field'); p.value = a.path || ''; p.placeholder = '/wp-admin'; p.maxLength = 101; p.autocomplete = 'off'; p.spellcheck = false;
      var r2 = el('div', 'jj-frow'); r2.appendChild(el('label', 'jj-flabel', 'Path')); r2.appendChild(p);
      r2.appendChild(el('div', 'jj-fhint', 'For example /wp-admin or /private: the path and everything under it. Letters, digits and . _ ~ - / only.'));
      body.appendChild(r2);
      function refresh() { r2.hidden = scope.value() !== 'path'; }
      host.addEventListener('change', refresh); refresh();
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true; msg.textContent = '';
        save({ auth: { path: scope.value() === 'path' ? p.value.trim() : '', users: a.users.map(function (u) { return { name: u.name }; }) } }, 'Saved.').then(close).catch(function (e) { go.disabled = false; fail(e, msg); });
      });
      body.appendChild(go);
    });
  }

  function authCard() {
    var a = cur.access && cur.access.auth;
    var c = card('Password protection', a ? (a.path ? 'Protects ' + a.path : 'Protects the whole site') : 'Off');
    if (!a) {
      c.appendChild(el('p', 'jj-act-sub', 'Ask for a user name and password before the site, or one path of it such as /wp-admin, can be opened. Certificate renewals keep working.'));
    } else {
      var list = el('div', 'jj-aclist');
      a.users.forEach(function (u) {
        var r = el('div', 'jj-acuser');
        r.appendChild(el('strong', '', u.name));
        var acts = el('div', 'jj-compacts');
        var ch = el('button', 'fm-btn fm-small', 'Change password'); ch.type = 'button'; ch.addEventListener('click', function () { userForm(u.name); });
        var rm = el('button', 'fm-btn fm-small', 'Remove'); rm.type = 'button'; rm.addEventListener('click', function () { removeUser(u.name); });
        acts.appendChild(ch); acts.appendChild(rm); r.appendChild(acts);
        list.appendChild(r);
      });
      c.appendChild(list);
    }
    var bar = el('div', 'jj-applybar');
    var add = el('button', 'fm-btn fm-primary', a ? 'Add user' : 'Turn on'); add.type = 'button';
    add.disabled = a && a.users.length >= 10;
    add.addEventListener('click', function () { userForm(null); });
    bar.appendChild(el('span', 'jj-applyhint', a ? 'Up to 10 users. Passwords are never shown again.' : 'Start by adding the first user.'));
    var right = el('div', 'jj-compacts');
    if (a) { var where = el('button', 'fm-btn', 'What to protect'); where.type = 'button'; where.addEventListener('click', pathForm); right.appendChild(where); }
    right.appendChild(add);
    bar.appendChild(right);
    c.appendChild(bar);
    return c;
  }

  // ---- Address rules -----------------------------------------------------------
  function ipCard() {
    var a = (cur.access && cur.access.ip) || null;
    var c = card('Allowed and refused addresses', a ? (a.mode === 'allow' ? 'Only listed addresses' : 'Listed addresses refused') : 'Off');
    var mode = settingRow(c, 'Rule', 'Only listed addresses: everyone else gets "forbidden". Refuse listed addresses: everyone else is let in. With a password too, both are needed.',
      [{ value: 'off', label: 'Off' }, { value: 'allow', label: 'Only listed addresses' }, { value: 'deny', label: 'Refuse listed addresses' }], a ? a.mode : 'off');
    var scope = settingRow(c, 'Where', 'The whole site, or one path and everything under it.', [{ value: 'site', label: 'The whole site' }, { value: 'path', label: 'One path' }], a && a.path ? 'path' : 'site');
    var pr = el('div', 'jj-frow');
    var p = el('input', 'field'); p.value = (a && a.path) || ''; p.placeholder = '/admin'; p.maxLength = 101; p.autocomplete = 'off'; p.spellcheck = false;
    pr.appendChild(el('label', 'jj-flabel', 'Path')); pr.appendChild(p); c.appendChild(pr);
    var lr = el('div', 'jj-frow');
    var t = el('textarea', 'field jj-textarea'); t.rows = 4; t.spellcheck = false; t.placeholder = '203.0.113.7\n198.51.100.0/24\n2001:db8::/32';
    t.value = a ? a.list.join('\n') : '';
    lr.appendChild(el('label', 'jj-flabel', 'Addresses (one per line, up to 30)')); lr.appendChild(t);
    lr.appendChild(el('div', 'jj-fhint', 'IPv4 or IPv6 addresses or ranges such as 198.51.100.0/24. Behind a proxy or CDN the web server sees the proxy’s address.'));
    c.appendChild(lr);
    var startText = t.value, startPath = p.value;
    function refresh() {
      var off = mode.pick.value() === 'off';
      scope.row.hidden = lr.hidden = off;
      pr.hidden = off || scope.pick.value() !== 'path';
    }
    var check = applyBar(c, [mode, scope], function () {
      var list = t.value.split(/[\s,]+/).filter(Boolean);
      var ip = mode.pick.value() === 'off' ? null : { mode: mode.pick.value(), path: scope.pick.value() === 'path' ? p.value.trim() : '', list: list };
      return save({ ip: ip }, ip ? 'The address rule is in place.' : 'The address rule is off.');
    });
    var btn = c.querySelector('.jj-applybar .fm-btn');
    function text() { check(); if (t.value !== startText || p.value !== startPath) { btn.disabled = false; btn.parentNode.classList.add('on'); } }
    [mode.host, scope.host].forEach(function (h) { h.addEventListener('change', refresh); });
    t.addEventListener('input', text); p.addEventListener('input', text);
    refresh();
    return c;
  }

  // ---- Traffic -------------------------------------------------------------------
  function trafficCard() {
    var a = cur.access || {};
    var c = card('Traffic', 'Slow down floods and known scanners');
    var rates = [{ value: '0', label: 'Off' }].concat([1, 2, 5, 10, 20, 50, 100].map(function (n) { return { value: String(n), label: n + ' per second' }; }));
    var rows = [];
    if (cur.rate_limit_available) {
      rows.push(settingRow(c, 'Requests per visitor', 'How many requests one address may make each second (bursts of 20 more are let through). Extra requests get "429 Too Many Requests".', rates, String(a.rate_limit || 0)));
    } else {
      var r = el('div', 'jj-act');
      var tx = el('div', 'jj-act-text');
      tx.appendChild(el('div', 'jj-act-title', 'Requests per visitor'));
      tx.appendChild(el('div', 'jj-act-sub', 'Not available on ' + (cur.webserver === 'apache' ? 'Apache' : 'Caddy') + ': it has no built-in request limit. It needs Nginx.'));
      r.appendChild(tx); c.appendChild(r);
    }
    var bots = settingRow(c, 'Block known attack tools', 'Refuses requests from attack tools that say who they are: ' + (cur.bad_bots || []).join(', ') + '.', ONOFF, onOff(a.block_bots));
    rows.push(bots);
    applyBar(c, rows, function () {
      var over = { block_bots: bots.pick.value() === 'on' };
      if (cur.rate_limit_available) { over.rate_limit = parseInt(rows[0].pick.value(), 10); }
      return save(over, 'Saved.');
    });
    return c;
  }

  // ---- Headers -------------------------------------------------------------------
  function headersCard() {
    var a = cur.access || {};
    var c = card('Security headers', 'Ask browsers to be stricter with this site');
    var rows = [];
    var hsts = settingRow(c, 'Always use HTTPS (HSTS)', cur.tls ? 'Browsers that visited once refuse plain HTTP for this long. Hard to undo: turn it on only when HTTPS works for good.' : 'Needs HTTPS. Turn on HTTPS on the Overview page first.',
      [{ value: '', label: 'Off' }, { value: '6m', label: '6 months' }, { value: '1y', label: '1 year' }], a.hsts || '');
    rows.push(hsts);
    var sub = settingRow(c, 'Include subdomains', 'Also applies HSTS to every subdomain. Only if all of them have HTTPS.', ONOFF, onOff(a.hsts_subdomains));
    rows.push(sub);
    rows.push(settingRow(c, 'Framing (X-Frame-Options)', 'Stops other sites from showing this one inside a frame (clickjacking).', [{ value: '', label: 'Off' }, { value: 'SAMEORIGIN', label: 'Only this site' }, { value: 'DENY', label: 'Never' }], a.frame_options || ''));
    rows.push(settingRow(c, 'No type guessing (nosniff)', 'Browsers use the declared type of each file instead of guessing it.', ONOFF, onOff(a.nosniff)));
    rows.push(settingRow(c, 'Referrer-Policy', 'How much of this site’s address a browser tells other sites.', [{ value: '', label: 'Off' }].concat((cur.referrer_policies || []).map(function (x) { return { value: x, label: x }; })), a.referrer_policy || ''));
    rows.push(settingRow(c, 'Content-Security-Policy', 'Strict: only this site’s own files. Relaxed: also inline code and HTTPS files (most themes need it). Upgrade: only loads plain-HTTP files over HTTPS. A strict policy can break a site; check it after turning it on.',
      [{ value: '', label: 'Off' }, { value: 'strict', label: 'Strict' }, { value: 'relaxed', label: 'Relaxed' }, { value: 'upgrade', label: 'Upgrade to HTTPS' }], a.csp || ''));
    function refresh() { sub.row.hidden = hsts.pick.value() === ''; }
    hsts.host.addEventListener('change', refresh); refresh();
    applyBar(c, rows, function () {
      var on = hsts.pick.value() !== '';
      return save({ hsts: hsts.pick.value(), hsts_subdomains: on && sub.pick.value() === 'on', frame_options: rows[2].pick.value(), nosniff: rows[3].pick.value() === 'on', referrer_policy: rows[4].pick.value(), csp: rows[5].pick.value() }, 'The headers are in place.');
    });
    return c;
  }

  // ---- Names and images ------------------------------------------------------------
  function namesCard() {
    var a = cur.access || {};
    var c = card('Address and images', 'One address for the site; images only on its own pages');
    var canon = settingRow(c, 'Main address', 'Visitors of the other form are sent here with a permanent redirect. The other form becomes a domain name of the site on the Overview page.',
      [{ value: '', label: 'Leave as it is' }, { value: 'bare', label: cur.bare }, { value: 'www', label: cur.www }], a.canonical || '');
    var hot = settingRow(c, 'Hotlink protection', 'Images (png, jpg, gif, webp, avif, svg) are refused to pages of other sites. Direct visits and this site’s own names are allowed.', ONOFF, onOff(a.hotlink));
    if (cur.canonical && cur.canonical.target && !cur.canonical.active) {
      c.appendChild(el('div', 'jj-fhint', cur.canonical.target + ' has no certificate yet. Renew the certificate on the Overview page; until then nothing is redirected.'));
    }
    applyBar(c, [canon, hot], function () { return save({ canonical: canon.pick.value(), hotlink: hot.pick.value() === 'on' }, 'Saved.'); });
    return c;
  }

  function draw() {
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', 'Access'));
    left.appendChild(el('div', 'jj-fwsub', cur.isolated ? 'This site is offline after an incident; these rules apply again when it is back.' : 'Who can open this site and how browsers should treat it. Certificate renewals are never blocked.'));
    top.appendChild(left);
    head.appendChild(top);
    box.appendChild(head);
    var ac = cur.access || {};
    box.appendChild(J.tiles([
      { key: 'auth', color: ac.auth ? 'lime' : 'dark', label: 'Password', value: ac.auth ? 'On' : 'Off', sub: ac.auth ? (ac.auth.path ? 'Protects ' + ac.auth.path + '.' : 'Protects the whole site.') : 'Anyone can open the site.' },
      { key: 'ip', color: 'purple', label: 'Addresses', value: ac.ip ? (ac.ip.mode === 'allow' ? 'Allow list' : 'Refuse list') : 'Open', sub: ac.ip ? 'Rules for visitor addresses.' : 'No address rules.' },
      { key: 'bots', color: 'yellow', label: 'Known scanners', value: ac.block_bots ? 'Blocked' : 'Allowed', sub: ac.block_bots ? 'Attack tools are refused.' : 'Attack tools are not refused.' },
      { key: 'tls', color: 'dark', label: 'HTTPS', value: cur.tls ? 'On' : 'Off', sub: cur.tls ? 'Visitors use an encrypted address.' : 'The site is served over HTTP only.' }
    ]));
    box.appendChild(authCard());
    box.appendChild(ipCard());
    box.appendChild(trafficCard());
    box.appendChild(headersCard());
    box.appendChild(namesCard());
  }

  function load() {
    return J.get(base).then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not load the access rules. Is the agent running?')); return; }
      cur = j;
      draw();
    });
  }
  load();
})();
