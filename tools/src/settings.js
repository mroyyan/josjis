(function () {
  'use strict';
  var J = window.JJ;
  var badge = { admin: 'u16ef57t', operator: 'u1oit9pg', viewer: 'u1x2kllo' };
  function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }

  function note(target, text) {
    target.textContent = '';
    target.appendChild(J.el('div', 'u1qazhe3', text));
  }

  J.get('/api/v1/settings').then(function (j) {
    if (!j || j.error) { return; }
    document.getElementById('port').textContent = j.port || '–';
    var h = document.getElementById('https');
    h.textContent = '';
    h.appendChild(document.createTextNode(j.https ? 'On' : 'Off'));
    if (!j.https) { h.appendChild(document.createElement('br')); h.appendChild(document.createTextNode('local only')); }
  });

  var users = document.getElementById('users');
  J.get('/api/v1/users').then(function (j) {
    if (!j) { return; }
    if (j.error) { note(users, 'Only administrators can see accounts.'); return; }
    users.textContent = '';
    j.users.forEach(function (u) {
      var r = J.el('div', 'uxo8dfj');
      var who = J.el('div', 'udhd6vl');
      who.appendChild(J.el('div', 'ur0wsim', u.username));
      who.appendChild(J.el('div', 'm uzsaurg', u.disabled ? 'disabled' : 'active'));
      r.appendChild(who);
      r.appendChild(J.el('span', badge[u.role] || 'u1x2kllo', cap(u.role)));
      r.appendChild(J.el('span', 'u1xn3lfm', u.mfa ? '2FA on' : 'No 2FA'));
      r.appendChild(J.el('span', 'u1pobysr', J.when(u.created)));
      users.appendChild(r);
    });
  });

  var recent = document.getElementById('recent');
  J.get('/api/v1/audit').then(function (j) {
    if (!j) { return; }
    if (j.error) { note(recent, 'Only administrators can read the audit log.'); return; }
    recent.textContent = '';
    (j.entries || []).slice(0, 5).forEach(function (e) {
      var r = J.el('div', 'uadn6j6');
      r.appendChild(J.el('span', 'ur15iwx', J.when(e.ts)));
      r.appendChild(J.el('span', 'u9oxvmb', e.actor || '-'));
      r.appendChild(J.el('span', 'u1yvj1fo', [e.action, e.target, e.result === 'ok' ? '' : '(' + e.result + ')'].filter(Boolean).join(' ')));
      r.appendChild(J.el('span', 'm u1fn07ko', e.ip));
      recent.appendChild(r);
    });
  });
})();
