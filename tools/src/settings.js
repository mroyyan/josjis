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
  var addrHost = el('div');
  box.appendChild(tiles); box.appendChild(addrHost); box.appendChild(duo);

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

  J.get('/api/v1/settings').then(function (j) {
    if (!j || j.error) { return; }
    port.querySelector('.jj-tn').textContent = j.port || '–';
    https.querySelector('.jj-tn').textContent = j.https ? 'On' : 'Off';
    https.querySelector('.jj-ts').textContent = j.https ? 'The panel is served over HTTPS.' : 'Local only. Reach it through an SSH tunnel, or put HTTPS in front.';
    ver.querySelector('.jj-tn').textContent = j.version ? 'v' + j.version : '–';
    ver.querySelector('.jj-ts').textContent = 'The program running now.';
    [port, https, ver].forEach(function (x) { x.querySelector('.jj-tn').classList.add('jj-tnsmall'); });
  });


  // How the panel is reached: private (tunnel or private network) or public (an IP address or a domain name),
  // and, for a public panel, its certificate and the way to give it a domain name.
  function addressCard() {
    J.get('/api/v1/panel/address').then(function (a) {
      addrHost.textContent = '';
      if (!a || a.error || !a.mode) { return; }
      var c = J.card('Panel address', a.mode === 'private' ? 'Private' : a.mode === 'ip' ? 'Public, by IP address' : 'Public, by domain name');
      function row(label, value) {
        var r = el('div', 'jj-frow jj-arow');
        r.appendChild(el('span', 'jj-flabel', label));
        r.appendChild(el('span', 'jj-avalue', value));
        c.appendChild(r);
      }
      if (a.mode === 'private') {
        c.appendChild(el('p', 'jj-act-sub', 'This panel can be opened only through a tunnel or a private network, so it is not visible from the internet. That is the safe default.'));
        c.appendChild(J.more('To open it to the internet, run this on the server (a person with access to the server must do it; the panel cannot do it for itself):', ['sudo josjis public enable', 'Then you can give it a domain name here. See docs/public-mode.md.'], 'How to make it public'));
        addrHost.appendChild(c);
        return;
      }
      row('Address', a.url || '');
      var cert = a.certificate || {};
      row('Certificate', (cert.kind === 'letsencrypt' ? 'Let’s Encrypt' : cert.kind === 'self-signed' ? 'Self-signed (the browser warns once)' : 'None') +
        (cert.valid_until ? ', valid until ' + new Date(cert.valid_until).toLocaleString() + ' (' + (cert.days_left >= 1 ? cert.days_left + ' days' : cert.hours_left + ' hours') + ' left)' : ''));
      var rn = a.renewal || {};
      row('Renewal', rn.result === 'ok' ? 'Automatic, last run worked' : rn.result === 'failed' ? 'The last renewal failed: ' + (rn.error || 'see the log') : 'Automatic, has not run yet');
      if (rn.note) { c.appendChild(el('p', 'jj-act-sub jj-warnline', rn.note)); }
      if (cert.fingerprint_sha256 && cert.kind === 'self-signed') { row('Fingerprint', cert.fingerprint_sha256); }

      var nameIn = el('input', 'field'); nameIn.placeholder = 'panel.example.com'; nameIn.autocomplete = 'off'; nameIn.spellcheck = false; nameIn.autocapitalize = 'none';
      if (a.mode === 'domain') { nameIn.value = a.name || ''; }
      var hint = el('div', 'jj-fhint');
      var fr = el('div', 'jj-frow');
      fr.appendChild(el('label', 'jj-flabel', 'Domain name'));
      fr.appendChild(nameIn); fr.appendChild(hint);
      c.appendChild(fr);
      hint.textContent = 'Point an A record of the name at this server first. The certificate is made when you press Use this name.';
      var check = el('button', 'fm-btn', 'Check the name'); check.type = 'button';
      check.addEventListener('click', function () {
        var n = nameIn.value.trim();
        if (!n) { hint.textContent = 'Type the name first.'; return; }
        J.get('/api/v1/panel/address?name=' + encodeURIComponent(n)).then(function (r) {
          var cd = r && r.candidate;
          hint.textContent = !cd ? 'Could not check.' : cd.resolves_here ? 'Good: ' + cd.name + ' points at this server.' : 'Not yet: ' + (cd.reason || 'the name does not point at this server.');
        });
      });
      var use = el('button', 'fm-btn fm-primary', 'Use this name'); use.type = 'button';
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert');
      function put(name, confirm, button) {
        button.disabled = true; msg.textContent = 'Working. A certificate can take a minute or two…';
        J.withCode(function () { return J.put ? J.put('/api/v1/panel/address', { name: name, confirm: confirm }) : fetch('/api/v1/panel/address', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify({ name: name, confirm: confirm }) }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); }); }).then(function (r) {
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not change the address.'); }
          var d = r.data || {};
          if (!d.changed) { msg.textContent = 'Nothing changed.'; button.disabled = false; return; }
          msg.textContent = 'Done. The panel restarts in a few seconds and moves to ' + d.url + ' . If this page does not follow, open that address.';
          setTimeout(function () { window.location.href = d.url; }, (d.restart_in_seconds || 4) * 1000 + 4000);
        }).catch(function (e) { button.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      }
      use.addEventListener('click', function () {
        var n = nameIn.value.trim().toLowerCase();
        if (!n) { msg.textContent = 'Type the domain name first.'; return; }
        J.ask({ title: 'Move the panel to ' + n + '?', text: 'The panel gets a certificate for this name and restarts on it. The address ' + (a.url || '') + ' stops working; the new one is shown when it is done. Nothing changes if the certificate cannot be made.', confirm: 'Use ' + n }).then(function (yes) { if (yes) { put(n, n, use); } });
      });
      var row2 = el('div', 'jj-stepnav');
      row2.appendChild(check); row2.appendChild(use);
      c.appendChild(row2);
      if (a.mode === 'domain') {
        var back = el('button', 'fm-btn', 'Go back to the IP address'); back.type = 'button';
        back.addEventListener('click', function () {
          J.ask({ title: 'Go back to the IP address?', text: 'The panel moves back to its IP address and restarts. The domain name stops working.', confirm: 'Go back' }).then(function (yes) { if (yes) { put('', 'ip', back); } });
        });
        c.appendChild(back);
      }
      c.appendChild(msg);
      addrHost.appendChild(c);
    });
  }
  addressCard();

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
