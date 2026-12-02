// API tokens: make one, see which are active, revoke one.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('st');
  if (!box) { return; }
  var SCOPES = ['system:read', 'services:read', 'services:write', 'components:read', 'sites:read', 'deployments:read', 'databases:read', 'backups:read', 'firewall:read', 'security:read', 'update:read', 'metrics:read'];
  var countTile = null, listHost = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  function ago(ts) {
    if (!ts) { return 'Never'; }
    var s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
    if (s < 90) { return 'Just now'; }
    if (s < 5400) { return Math.round(s / 60) + ' min ago'; }
    if (s < 129600) { return Math.round(s / 3600) + ' h ago'; }
    return Math.round(s / 86400) + ' days ago';
  }

  function revoke(t) {
    J.modal('Revoke ' + t.name + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Anything using this token stops working at once.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Revoke token');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        fetch('/api/v1/tokens/' + t.id, { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' } })
          .then(function () { close(); J.toast('Revoked.'); return load(); });
      });
      body.appendChild(go);
    });
  }

  function row(t) {
    var r = el('div', 'jj-tokrow');
    var n = el('div', 'jj-compname2');
    n.appendChild(el('strong', '', t.name));
    n.appendChild(el('small', 'jj-compver', t.prefix));
    r.appendChild(n);
    var sc = el('div', 'jj-tokscopes');
    t.scopes.forEach(function (s) { sc.appendChild(el('span', 'jj-wpchip' + (/:write$/.test(s) ? ' jj-wpchip-warn' : ''), s)); });
    // Team access: a token limited to sites says which.
    if (t.sites) { sc.appendChild(el('span', 'jj-wpchip jj-wpchip-warn', t.sites.length ? 'only ' + t.sites.join(', ') : 'no site')); }
    r.appendChild(sc);
    var ex = el('div', 'jj-compname2');
    ex.appendChild(el('strong', '', t.active ? J.when(t.expires) : 'Inactive'));
    ex.appendChild(el('small', '', 'Used ' + ago(t.last_used).toLowerCase() + ' · ' + t.owner));
    r.appendChild(ex);
    var act = el('div', 'jj-compacts');
    if (t.active) {
      var b = el('button', 'fm-btn fm-small', 'Revoke');
      b.type = 'button';
      b.addEventListener('click', function () { revoke(t); });
      act.appendChild(b);
    }
    r.appendChild(act);
    return r;
  }

  function load() {
    return J.get('/api/v1/tokens').then(function (j) {
      if (!j) { return; }
      listHost.textContent = '';
      if (j.error) { listHost.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only administrators can manage tokens.' : 'Could not load tokens.')); return; }
      var active = j.tokens.filter(function (t) { return t.active; }).length;
      countTile.querySelector('.jj-tn').textContent = String(active);
      countTile.querySelector('.jj-ts').textContent = active === 1 ? 'active token' : 'active tokens';
      if (!j.tokens.length) { listHost.appendChild(el('div', 'jj-empty', 'No tokens yet. Make one on the left.')); return; }
      J.paginate(listHost, j.tokens, row, { size: 8 });
    });
  }

  var bento = el('div', 'jj-bento jj-bento-rev');
  var side = el('div', 'jj-bento-side jj-fwside');
  countTile = J.tile('lime', 'API tokens', '–', 'active tokens');
  side.appendChild(countTile);

  var form = J.card('New token');
  form.classList.add('jj-tokform');
  form.appendChild(el('p', 'jj-dtext', 'A token can never do more than the person who made it. It expires after 90 days unless you choose another time, cannot run administrator or second-factor actions, and every change it makes is in the audit log.'));
  function field(label, node) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); form.appendChild(r); }
  var name = el('input', 'field'); name.placeholder = 'CI deploy'; name.maxLength = 60; name.autocomplete = 'off';
  field('Name', name);
  var scopeHost = el('div', 'scopes');
  var scopePick = J.select(scopeHost, { options: SCOPES.map(function (s) { return { value: s, label: s }; }), multiple: true, placeholder: 'Select scopes', label: 'Scopes' });
  field('Scopes', scopeHost);
  form.lastChild.appendChild(el('div', 'jj-fhint', 'metrics:read is for a Prometheus scraper: it cannot be combined with another scope or a site limit.'));
  // Team access: a token can be limited to some sites when it is made; the
  // limit can never be changed later.
  var siteHost = el('div', 'scopes'), sitePick = null;
  field('Sites (optional)', siteHost);
  form.lastChild.appendChild(el('div', 'jj-fhint', 'Leave empty for every site. A token limited to sites can only read those sites (sites:read, deployments:read); the limit is fixed for its whole life.'));
  J.get('/api/v1/sites').then(function (j) {
    var names = (j && j.sites ? j.sites : []).map(function (s) { return s.domain; }).sort();
    sitePick = J.select(siteHost, { options: names.map(function (d) { return { value: d, label: d }; }), multiple: true, placeholder: 'All sites', label: 'Sites' });
  });
  var dayHost = el('div', 'scopes');
  var dayPick = J.select(dayHost, { options: [{ value: '30', label: '30 days' }, { value: '90', label: '90 days' }, { value: '365', label: '1 year' }], value: '90', label: 'Expiry' });
  field('Expires after', dayHost);
  var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); form.appendChild(msg);
  var go = el('button', 'fm-btn fm-primary jj-addgo', 'Create token');
  go.type = 'button';
  go.addEventListener('click', function () {
    if (!name.value.trim()) { msg.textContent = 'Give the token a name.'; name.focus(); return; }
    if (!scopePick.values().length) { msg.textContent = 'Pick at least one scope.'; return; }
    go.disabled = true; msg.textContent = '';
    J.confirm2FA().then(function () {
      var req = { name: name.value.trim(), scopes: scopePick.values(), expires_days: parseInt(dayPick.value(), 10) };
      if (sitePick && sitePick.values().length) { req.sites = sitePick.values(); }
      return J.post('/api/v1/tokens', req);
    }).then(function (r) {
      if (r.status !== 201) { throw new Error(r.data.error || 'Could not create the token.'); }
      name.value = ''; scopePick.reset(); dayPick.reset(); if (sitePick) { sitePick.reset(); }
      J.reveal('Your new token', 'Copy it now. Only its hash is stored, so it cannot be shown again.', r.data.token);
      return load();
    }).catch(function (e) { if (e.message !== 'Cancelled.') { msg.textContent = e.message; } }).then(function () { go.disabled = false; });
  });
  form.appendChild(go);
  side.appendChild(form);

  var main = el('div', 'jj-bento-main');
  var list = J.card('Active tokens');
  var hd = el('div', 'jj-tokrow jj-thead');
  ['Token', 'Scopes', 'Expires', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
  list.appendChild(hd);
  listHost = el('div', 'jj-wplist');
  list.appendChild(listHost);
  main.appendChild(list);
  bento.appendChild(side); bento.appendChild(main);
  box.appendChild(bento);
  load();
})();
