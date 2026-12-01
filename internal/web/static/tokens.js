(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('tokens');
  var msg = document.getElementById('msg');
  var SCOPES = ['system:read', 'services:read', 'services:write', 'components:read', 'sites:read', 'deployments:read', 'databases:read', 'backups:read', 'firewall:read', 'security:read', 'update:read'];

  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }

  var scopePick = J.select(document.getElementById('scopes'), {
    options: SCOPES.map(function (s) { return { value: s, label: s }; }),
    multiple: true, placeholder: 'Select scopes', label: 'Scopes'
  });
  var expiryPick = J.select(document.getElementById('days'), {
    options: [{ value: '30', label: 'Expires in 30 days' }, { value: '90', label: 'Expires in 90 days' }, { value: '365', label: 'Expires in 1 year' }],
    value: '90', label: 'Expiry'
  });

  function ago(ts) {
    if (!ts) { return 'Never'; }
    var s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
    if (s < 90) { return 'Just now'; }
    if (s < 5400) { return Math.round(s / 60) + ' min ago'; }
    if (s < 129600) { return Math.round(s / 3600) + ' h ago'; }
    return Math.round(s / 86400) + ' days ago';
  }

  function row(t) {
    var r = J.el('div', 'u1cr2mwo');
    var n = J.el('div', 'uebbzyi');
    n.appendChild(J.el('div', 'ur0wsim', t.name));
    n.appendChild(J.el('div', 'm u5aig9x', t.prefix));
    r.appendChild(n);
    var sc = J.el('div', 'uawzgb1');
    t.scopes.forEach(function (s) { sc.appendChild(J.el('span', 'm ' + (/:write$/.test(s) ? 'u1wmf8sv' : 'u1rgscws'), s)); });
    r.appendChild(sc);
    r.appendChild(J.el('span', 'u1j0d5d8', t.active ? J.when(t.expires) : 'Inactive'));
    r.appendChild(J.el('span', 'm u1jl98pq', t.owner));
    r.appendChild(J.el('span', 'u17zjd6n', ago(t.last_used)));
    if (t.active) {
      var b = J.el('button', 'u1f3oqhi', 'Revoke');
      b.type = 'button';
      b.addEventListener('click', function () {
        if (!window.confirm('Revoke "' + t.name + '"? Anything using it stops working at once.')) { return; }
        fetch('/api/v1/tokens/' + t.id, {
          method: 'DELETE', credentials: 'same-origin',
          headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
        }).then(load);
      });
      r.appendChild(b);
    } else {
      r.appendChild(J.el('span'));
    }
    return r;
  }

  function load() {
    return J.get('/api/v1/tokens').then(function (j) {
      if (!j) { return; }
      list.textContent = '';
      if (j.error) { list.appendChild(J.el('div', 'uz70www', j.error === 403 ? 'Only administrators can manage tokens.' : 'Could not load tokens.')); return; }
      if (!j.tokens.length) { list.appendChild(J.el('div', 'uz70www empty', 'No tokens yet.')); }
      j.tokens.forEach(function (t) { list.appendChild(row(t)); });
    });
  }

  document.getElementById('create').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('');
    var scopes = scopePick.values();
    J.post('/api/v1/auth/reauth', { code: document.getElementById('tcode').value.trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return J.post('/api/v1/tokens', { name: document.getElementById('tname').value.trim(), scopes: scopes, expires_days: parseInt(expiryPick.value(), 10) });
    }).then(function (r) {
      if (r.status !== 201) { throw new Error(r.data.error || 'Could not create the token.'); }
      document.getElementById('token-out').textContent = r.data.token;
      document.getElementById('new-token').hidden = false;
      document.getElementById('create').reset();
      scopePick.reset(); expiryPick.reset();
      go.disabled = false;
      return load();
    }).catch(function (err) { say(err.message, true); go.disabled = false; });
  });

  document.getElementById('copy').addEventListener('click', function () {
    var t = document.getElementById('token-out').textContent;
    if (navigator.clipboard) { navigator.clipboard.writeText(t); this.textContent = 'Copied'; }
  });

  load();
})();
