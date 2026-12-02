// General: how the panel is set up, who has access, and what happened lately.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('st');
  if (!box) { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }

  var tiles = el('div', 'jj-tiles4');
  var duo = el('div', 'jj-stduo');
  var usersCard = J.card('Users and access');
  var recentCard = J.card('Recent activity');
  var more = el('a', 'jj-card-hint jj-cardlink', 'All logs');
  more.href = '/logs';
  recentCard.querySelector('.jj-card-head').appendChild(more);
  var usersBox = el('div', 'jj-wplist'), recentBox = el('div', 'jj-wplist');
  usersCard.appendChild(usersBox); recentCard.appendChild(recentBox);
  duo.appendChild(usersCard); duo.appendChild(recentCard);
  box.appendChild(tiles); box.appendChild(duo);

  function placeholder(host, text) { host.textContent = ''; host.appendChild(el('div', 'jj-empty', text)); }

  // The four tiles: sign-in, port, HTTPS, version.
  var two = J.tile('lime', 'Two-factor sign-in', 'Required', 'Everyone signs in with an authenticator app.');
  two.querySelector('.jj-tn').classList.add('jj-tnsmall');
  var port = J.tile('purple', 'Panel port', '–', 'Where the panel listens on this server.');
  var https = J.tile('yellow', 'HTTPS', '–', '…');
  var ver = J.tile('dark', 'Version', '–', '…');
  var upd = el('a', 'jj-tilebtn', 'Check for updates');
  upd.href = '/updates';
  var ub = el('div', 'jj-tilebtns'); ub.appendChild(upd); ver.appendChild(ub);
  [two, port, https, ver].forEach(function (x) { tiles.appendChild(x); });
  // This server: its health history and its operating system settings.
  var srvLinks = el('div', 'jj-tilebtns');
  [['Monitoring', '/monitoring'], ['Uptime', '/uptime'], ['Server', '/server']].forEach(function (l) { var a = el('a', 'jj-tilebtn', l[0]); a.href = l[1]; srvLinks.appendChild(a); });
  port.appendChild(srvLinks);

  J.get('/api/v1/settings').then(function (j) {
    if (!j || j.error) { return; }
    port.querySelector('.jj-tn').textContent = j.port || '–';
    https.querySelector('.jj-tn').textContent = j.https ? 'On' : 'Off';
    https.querySelector('.jj-ts').textContent = j.https ? 'The panel is served over HTTPS.' : 'Local only. Reach it through an SSH tunnel, or put HTTPS in front.';
    ver.querySelector('.jj-tn').textContent = j.version ? 'v' + j.version : '–';
    ver.querySelector('.jj-ts').textContent = 'The program running now.';
    [port, https, ver].forEach(function (x) { x.querySelector('.jj-tn').classList.add('jj-tnsmall'); });
  });

  placeholder(usersBox, 'Loading…'); placeholder(recentBox, 'Loading…');

  J.get('/api/v1/users').then(function (j) {
    if (!j) { return; }
    if (j.error) { placeholder(usersBox, 'Only administrators can see accounts.'); return; }
    usersBox.textContent = '';
    j.users.forEach(function (u) {
      var r = el('div', 'jj-userrow');
      var who = el('div', 'jj-compname2');
      who.appendChild(el('strong', '', u.username));
      who.appendChild(el('small', '', u.disabled ? 'Disabled' : 'Active · since ' + J.when(u.created)));
      r.appendChild(who);
      r.appendChild(el('span', 'jj-chkpill' + (u.role === 'admin' ? ' jj-role-admin' : ''), cap(u.role)));
      r.appendChild(el('span', 'jj-chkpill ' + (u.mfa ? 'jj-chk-ok' : 'jj-chk-warn'), u.mfa ? '2FA on' : 'No 2FA'));
      usersBox.appendChild(r);
    });
  });

  J.get('/api/v1/audit?limit=100').then(function (j) {
    if (!j) { return; }
    if (j.error) { placeholder(recentBox, 'Only administrators can read the audit log.'); return; }
    recentBox.textContent = '';
    var shown = (j.entries || []).filter(function (e) { return e.result !== 'started'; }).slice(0, 6);
    if (!shown.length) { placeholder(recentBox, 'Nothing yet.'); return; }
    shown.forEach(function (e) {
      var r = el('div', 'jj-recentrow');
      var t = el('div', 'jj-compname2');
      t.appendChild(el('strong', 'jj-recentact', e.action));
      t.appendChild(el('small', '', [e.actor || '–', e.target].filter(Boolean).join(' · ')));
      r.appendChild(t);
      var side = el('div', 'jj-recentside');
      side.appendChild(el('span', 'jj-chkpill ' + (e.result === 'ok' ? 'jj-chk-ok' : e.result === 'failed' ? 'jj-lg-bad' : 'jj-chk-warn'), e.result === 'ok' ? 'Done' : cap(e.result)));
      side.appendChild(el('small', '', J.when(e.ts)));
      r.appendChild(side);
      recentBox.appendChild(r);
    });
  });
})();
