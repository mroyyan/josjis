// Account: your password, passkeys and recovery codes, your sessions, the colour theme of this browser, and (for administrators) everyone's access.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('st');
  if (!box) { return; }
  var MORE_ICON = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
  var ROLES = [{ value: 'viewer', label: 'Viewer' }, { value: 'operator', label: 'Operator' }, { value: 'admin', label: 'Admin' }];
  var me = null, sessHost = null, usersHost = null, sessCount = null, signAll = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  function send(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (r) { return r.json().catch(function () { return {}; }).then(function (j) { return { status: r.status, data: j }; }); });
  }
  function credentials(d, who) {
    return 'Account: ' + who + '\nOne-time password: ' + d.password + '\nAuthenticator key: ' + d.secret +
      '\nSetup link: ' + d.otpauth + '\nRecovery codes:\n  ' + d.recovery_codes.join('\n  ');
  }
  function ago(ts) {
    var s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
    if (s < 90) { return 'just now'; }
    if (s < 5400) { return Math.round(s / 60) + ' min ago'; }
    return Math.round(s / 3600) + ' h ago';
  }

  // ---- Password and recovery codes ---------------------------------------------
  function passwordCard(forced) {
    var c = J.card('Password', forced ? 'You must choose a new one' : '');
    function field(label, ph) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); var i = el('input', 'field'); i.type = 'password'; i.placeholder = ph; i.autocomplete = 'off'; r.appendChild(i); c.appendChild(r); return i; }
    var cur = field('Current password', 'Current password');
    var nw = field('New password', 'At least 12 characters');
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);
    var go = el('button', 'fm-btn fm-primary jj-addgo', 'Change password');
    go.type = 'button';
    go.addEventListener('click', function () {
      go.disabled = true; msg.textContent = '';
      send('POST', '/api/v1/account/password', { current: cur.value, 'new': nw.value }).then(function (r) {
        go.disabled = false;
        if (r.status !== 200) { msg.textContent = r.data.error || 'Could not change the password.'; return; }
        cur.value = ''; nw.value = '';
        J.toast('Password changed. Your other sessions were signed out.');
        if (forced) { window.location.assign('/account'); } else { loadSessions(); }
      });
    });
    c.appendChild(go);
    return c;
  }

  function recoveryTile() {
    var t = J.tile('dark', 'Recovery codes', null, 'One-time codes for when your authenticator app is lost. New codes replace the old ones.');
    var b = el('div', 'jj-tilebtns');
    var go = el('button', 'jj-tilebtn', 'New recovery codes');
    go.type = 'button';
    go.addEventListener('click', function () {
      J.modal('Replace all recovery codes?', function (body, close) {
        body.appendChild(el('p', 'jj-dtext', 'The old codes stop working at once.'));
        var ok = el('button', 'fm-btn fm-primary jj-addgo', 'Make new codes');
        ok.type = 'button';
        ok.addEventListener('click', function () {
          ok.disabled = true;
          J.confirm2FA().then(function () { return send('POST', '/api/v1/account/recovery'); }).then(function (r) {
            if (r.status !== 200) { throw new Error(r.data.error || 'Could not create codes.'); }
            close();
            J.reveal('New recovery codes', 'Keep them somewhere safe. They are not shown again.', r.data.codes.join('\n'));
          }).catch(function (e) { ok.disabled = false; fail(e); });
        });
        body.appendChild(ok);
      });
    });
    b.appendChild(go); t.appendChild(b);
    return t;
  }

  // ---- Passkeys ------------------------------------------------------------------
  // A passkey (security key, phone, laptop) can replace the authenticator code after
  // the password. Adding or removing one needs a fresh code and the password; the
  // keys themselves never leave the device, the panel keeps only public keys.
  var pkHost = null, pkNote = null, pkLogin = null, pkAdd = null, pkData = null;
  function toBuf(s) {
    s = s.replace(/-/g, '+').replace(/_/g, '/');
    while (s.length % 4) { s += '='; }
    var bin = atob(s), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) { out[i] = bin.charCodeAt(i); }
    return out.buffer;
  }
  function fromBuf(buf) {
    var b = new Uint8Array(buf), bin = '';
    for (var i = 0; i < b.length; i++) { bin += String.fromCharCode(b[i]); }
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  function passkeysOK() { return !!(window.PublicKeyCredential && navigator.credentials && navigator.credentials.create); }

  function passwordRow(body) {
    var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', 'Your password'));
    var pw = el('input', 'field'); pw.type = 'password'; pw.autocomplete = 'current-password'; r.appendChild(pw); body.appendChild(r);
    return pw;
  }

  function addPasskey() {
    J.modal('Add a passkey', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Your device asks for its PIN, fingerprint or face. The key stays on the device; the panel keeps only the public part.'));
      var r1 = el('div', 'jj-frow'); r1.appendChild(el('label', 'jj-flabel', 'Name'));
      var name = el('input', 'field'); name.maxLength = 40; name.placeholder = 'Laptop, phone, security key'; name.autocomplete = 'off'; r1.appendChild(name); body.appendChild(r1);
      var pw = passwordRow(body);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Add passkey');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!pw.value) { msg.textContent = 'Type your password.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          return send('POST', '/api/v1/account/passkeys/register/options', { password: pw.value, name: name.value });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not start.'); }
          var o = r.data;
          return navigator.credentials.create({ publicKey: {
            rp: o.rp, user: { id: toBuf(o.user.id), name: o.user.name, displayName: o.user.displayName },
            challenge: toBuf(o.challenge), pubKeyCredParams: o.pubKeyCredParams, timeout: o.timeout,
            excludeCredentials: (o.excludeCredentials || []).map(function (c) { return { type: c.type, id: toBuf(c.id) }; }),
            authenticatorSelection: o.authenticatorSelection, attestation: o.attestation
          } });
        }).then(function (cred) {
          if (!cred) { throw new Error('Cancelled.'); }
          var t = typeof cred.response.getTransports === 'function' ? cred.response.getTransports() : [];
          return send('POST', '/api/v1/account/passkeys/register', {
            client_data: fromBuf(cred.response.clientDataJSON), attestation: fromBuf(cred.response.attestationObject), transports: t
          });
        }).then(function (r) {
          if (r.status !== 201) { throw new Error(r.data.error || 'Could not add the passkey.'); }
          close(); J.toast('Passkey added.'); loadPasskeys();
        }).catch(function (e) {
          go.disabled = false;
          var m = e && e.name === 'NotAllowedError' ? 'The request was cancelled or timed out.' : (e && e.message);
          msg.textContent = m === 'Cancelled.' ? '' : (m || 'Could not add the passkey.');
        });
      });
      body.appendChild(go);
      setTimeout(function () { name.focus(); }, 0);
    });
  }

  function removePasskey(p) {
    J.modal('Remove “' + p.name + '”?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'It stops working at once. Your authenticator app and recovery codes still work.'));
      var pw = passwordRow(body);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove passkey');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!pw.value) { msg.textContent = 'Type your password.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () { return send('POST', '/api/v1/account/passkeys/' + p.id + '/delete', { password: pw.value }); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not remove the passkey.'); }
          close(); loadPasskeys();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  function setPasswordless(on) {
    if (!on) {
      send('POST', '/api/v1/account/passkeys/login', { enabled: false }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not change the setting.'); }
        loadPasskeys();
      }).catch(fail);
      return;
    }
    var hasSynced = !!(pkData && pkData.passkeys.some(function (p) { return p.synced; }));
    var refuse = !!(pkData && pkData.refuse_synced);
    J.modal('Sign in with a passkey alone?', function (body, close) {
      if (hasSynced) {
        var warn = el('div', 'jj-dmsg', refuse
          ? 'Warning: you have a synced passkey. The administrator has set the panel to refuse synced passkeys for passwordless sign-in, so only a passkey that stays on one device (a hardware security key, for example) will work for it.'
          : 'Warning: you have a synced passkey. A synced passkey is copied by your phone or password manager account (Apple, Google, Microsoft, 1Password and so on) to your other devices. That is convenient and survives a lost phone, but anyone who gets into that account can sign in to this panel as you without your password or authenticator code. A passkey that stays on one device is safer for this.');
        warn.setAttribute('role', 'alert');
        body.appendChild(warn);
      }
      body.appendChild(el('p', 'jj-dtext', 'On the sign-in page you can then choose a passkey without typing the password or a code. The PIN or fingerprint of your device counts as both. Only turn this on if your devices are protected by a PIN or biometrics.'));
      var pw = passwordRow(body);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Turn on');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!pw.value) { msg.textContent = 'Type your password.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () { return send('POST', '/api/v1/account/passkeys/login', { enabled: true, password: pw.value }); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not change the setting.'); }
          close(); loadPasskeys();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  function passkeyRow(p) {
    var r = el('div', 'jj-sessrow');
    var n = el('div', 'jj-compname2');
    n.appendChild(el('strong', 'jj-compver', p.name));
    n.appendChild(el('small', '', 'Added ' + J.when(p.created) + ' · ' + (p.last_used ? 'used ' + ago(p.last_used) : 'not used yet') + (p.synced ? ' · synced between devices' : '') + (p.usable ? '' : ' · for another address')));
    r.appendChild(n);
    var act = el('div', 'jj-compacts');
    var b = el('button', 'fm-btn fm-small', 'Remove');
    b.type = 'button';
    b.addEventListener('click', function () { removePasskey(p); });
    act.appendChild(b); r.appendChild(act);
    return r;
  }

  function loadPasskeys() {
    return J.get('/api/v1/account/passkeys').then(function (j) {
      if (!j || j.error) { return; }
      pkData = j;
      pkAdd.disabled = !(passkeysOK() && j.available) || j.passkeys.length >= j.max;
      pkNote.textContent = !passkeysOK() ? 'This browser cannot use passkeys here.' : (!j.available ? j.reason : '');
      pkNote.hidden = !pkNote.textContent;
      J.paginate(pkHost, j.passkeys, passkeyRow, { size: 5 });
      pkLogin.textContent = '';
      if (j.passkeys.length) {
        pkLogin.appendChild(el('div', 'jj-fhint', j.login ? 'Passwordless sign-in is on: a passkey alone signs you in.' : 'Sign-in asks for your password, then a passkey or an authenticator code.'));
        var b = el('button', 'fm-btn fm-small', j.login ? 'Turn off passwordless sign-in' : 'Turn on passwordless sign-in…');
        b.type = 'button';
        b.addEventListener('click', function () { setPasswordless(!j.login); });
        pkLogin.appendChild(b);
        if (j.passkeys.some(function (p) { return p.synced; })) {
          pkLogin.appendChild(el('div', 'jj-fhint', j.refuse_synced
            ? 'Synced passkeys are refused for passwordless sign-in on this panel; they still work as the second step after the password.'
            : 'A passkey marked "synced" lives in an account that copies it to other devices. Passwordless sign-in with it is only as safe as that account.'));
        }
        if (me && me.role === 'admin') {
          var pol = el('button', 'fm-btn fm-small', j.refuse_synced ? 'Allow synced passkeys for passwordless sign-in' : 'Refuse synced passkeys for passwordless sign-in');
          pol.type = 'button';
          pol.addEventListener('click', function () {
            pol.disabled = true;
            J.withCode(function () { return send('PUT', '/api/v1/account/passkeys/policy', { refuse_synced: !j.refuse_synced }); }).then(function (r) {
              if (r.status !== 200) { throw new Error(r.data.error || 'Could not change the setting.'); }
              loadPasskeys();
            }).catch(function (e) { pol.disabled = false; fail(e); });
          });
          pkLogin.appendChild(pol);
        }
      } else {
        pkLogin.appendChild(el('div', 'jj-fhint', 'No passkeys yet. After adding one you can use it instead of the authenticator code.'));
      }
    });
  }

  function passkeyCard() {
    var c = J.card('Passkeys');
    pkAdd = el('button', 'fm-btn fm-small', 'Add passkey');
    pkAdd.type = 'button'; pkAdd.disabled = true;
    pkAdd.addEventListener('click', addPasskey);
    c.querySelector('.jj-card-head').appendChild(pkAdd);
    pkNote = el('div', 'jj-fhint'); pkNote.hidden = true; c.appendChild(pkNote);
    pkHost = el('div', 'jj-wplist'); c.appendChild(pkHost);
    pkLogin = el('div', 'jj-pklogin'); c.appendChild(pkLogin);
    return c;
  }

  // ---- Sessions ------------------------------------------------------------------
  function sessionRow(s) {
    var r = el('div', 'jj-sessrow');
    var n = el('div', 'jj-compname2');
    n.appendChild(el('strong', 'jj-compver', s.ip || 'unknown'));
    n.appendChild(el('small', '', 'Signed in ' + J.when(s.created) + ' · active ' + ago(s.last_seen)));
    r.appendChild(n);
    var act = el('div', 'jj-compacts');
    if (s.current) { act.appendChild(el('span', 'jj-chkpill jj-chk-ok', 'This session')); }
    else {
      var b = el('button', 'fm-btn fm-small', 'Sign out');
      b.type = 'button';
      b.addEventListener('click', function () { send('DELETE', '/api/v1/account/sessions/' + encodeURIComponent(s.id)).then(loadSessions); });
      act.appendChild(b);
    }
    r.appendChild(act);
    return r;
  }

  function loadSessions() {
    return J.get('/api/v1/account/sessions').then(function (j) {
      if (!j || j.error) { return; }
      sessCount.querySelector('.jj-tn').textContent = String(j.sessions.length);
      signAll.hidden = j.sessions.length < 2;
      J.paginate(sessHost, j.sessions, sessionRow, { size: 6 });
    });
  }

  // ---- Team access: limit a viewer or operator to some sites ----------------------
  // An administrator always has every site; the panel refuses to limit one.
  var limits = {}, siteNames = null;
  function sitesList() {
    if (siteNames) { return Promise.resolve(siteNames); }
    return J.get('/api/v1/sites').then(function (j) {
      siteNames = (j && j.sites ? j.sites : []).map(function (s) { return s.domain; }).sort();
      return siteNames;
    });
  }
  function limitText(u) {
    var l = limits[u.username];
    if (u.role === 'admin' || !l) { return 'every site'; }
    return l.length ? 'only ' + l.join(', ') : 'no site';
  }
  // A picker: "Every site" or "Only these sites" with the list. get() returns
  // null for every site, or the chosen list.
  function sitePicker(body, names, current) {
    var r1 = el('div', 'jj-frow'); r1.appendChild(el('label', 'jj-flabel', 'Sites'));
    var modeHost = el('div', 'scopes'); r1.appendChild(modeHost); body.appendChild(r1);
    var mode = J.select(modeHost, { options: [{ value: 'all', label: 'Every site' }, { value: 'some', label: 'Only these sites' }], value: current ? 'some' : 'all', label: 'Sites' });
    var r2 = el('div', 'jj-frow');
    var listHost = el('div', 'scopes'); r2.appendChild(listHost); body.appendChild(r2);
    var pick = J.select(listHost, { options: names.map(function (d) { return { value: d, label: d }; }), values: current || [], multiple: true, placeholder: 'Choose sites', label: 'Sites' });
    r2.appendChild(el('div', 'jj-fhint', 'Their role applies inside these sites only. They cannot see server-wide pages, other sites, databases, backups or settings.'));
    function sync() { r2.hidden = mode.value() !== 'some'; }
    modeHost.addEventListener('change', sync); sync();
    return { get: function () { return mode.value() === 'some' ? pick.values() : null; } };
  }
  function changeSites(u) {
    sitesList().then(function (names) {
      J.modal('Sites of ' + u.username, function (body, close) {
        var picker = sitePicker(body, names, limits[u.username] || null);
        var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
        var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save sites');
        go.type = 'button';
        go.addEventListener('click', function () {
          go.disabled = true; msg.textContent = '';
          J.confirm2FA().then(function () { return send('PUT', '/api/v1/users/' + encodeURIComponent(u.username) + '/sites', { sites: picker.get() }); }).then(function (x) {
            if (x.status !== 200) { throw new Error(x.data.error || 'Could not change the sites.'); }
            close(); loadUsers();
          }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
        });
        body.appendChild(go);
      });
    });
  }

  // ---- Users (administrators) ----------------------------------------------------
  function addUser() {
    J.modal('Add a user', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'They get a one-time password and an authenticator key to set up, and must change the password at their first sign-in.'));
      var r1 = el('div', 'jj-frow'); r1.appendChild(el('label', 'jj-flabel', 'Username'));
      var name = el('input', 'field'); name.maxLength = 32; name.autocomplete = 'off'; name.placeholder = 'alex'; r1.appendChild(name); body.appendChild(r1);
      var r2 = el('div', 'jj-frow'); r2.appendChild(el('label', 'jj-flabel', 'Role'));
      var host = el('div', 'scopes'); r2.appendChild(host); body.appendChild(r2);
      var role = J.select(host, { options: ROLES, value: 'viewer', label: 'Role' });
      var picker = sitePicker(body, siteNames || [], null);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Create user');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!name.value.trim()) { msg.textContent = 'Type a username.'; return; }
        go.disabled = true; msg.textContent = '';
        var only = picker.get();
        if (only && role.value() === 'admin') { msg.textContent = 'An administrator always has every site.'; go.disabled = false; return; }
        var created = null;
        J.confirm2FA().then(function () { return send('POST', '/api/v1/users', { username: name.value.trim(), role: role.value() }); }).then(function (r) {
          if (r.status !== 201) { throw new Error(r.data.error || 'Could not create the user.'); }
          created = r;
          // The limit is in place before the sign-in details are shown.
          if (!only) { return created; }
          return send('PUT', '/api/v1/users/' + encodeURIComponent(name.value.trim()) + '/sites', { sites: only }).then(function (x) {
            if (x.status !== 200) { throw new Error('The user was made, but limiting the sites failed: ' + (x.data.error || x.status) + '. Disable the user or set the sites again.'); }
            return created;
          });
        }).then(function (r) {
          close();
          J.reveal('Sign-in details for ' + name.value.trim(), 'Shown once. The password must be changed at the first sign-in.', credentials(r.data, name.value.trim()));
          loadUsers();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
      setTimeout(function () { name.focus(); }, 0);
    });
  }

  function changeRole(u) {
    J.modal('Role of ' + u.username, function (body, close) {
      var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', 'Role'));
      var host = el('div', 'scopes'); r.appendChild(host); body.appendChild(r);
      var role = J.select(host, { options: ROLES, value: u.role, label: 'Role' });
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save role');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.confirm2FA().then(function () { return send('POST', '/api/v1/users/' + encodeURIComponent(u.username), { role: role.value(), disabled: u.disabled }); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not update the user.'); }
          close(); loadUsers();
        }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }
  function setDisabled(u, off) {
    J.confirm2FA().then(function () { return send('POST', '/api/v1/users/' + encodeURIComponent(u.username), { role: u.role, disabled: off }); }).then(function (x) {
      if (x.status !== 200) { throw new Error(x.data.error || 'Could not update the user.'); }
      loadUsers();
    }).catch(fail);
  }
  function resetUser(u) {
    J.modal('Reset the sign-in of ' + u.username + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Their password, authenticator and recovery codes are replaced. They sign in with new one-time details.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Reset sign-in');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.confirm2FA().then(function () { return send('POST', '/api/v1/users/' + encodeURIComponent(u.username) + '/reset'); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not reset.'); }
          close();
          J.reveal('New sign-in details for ' + u.username, 'Shown once.', credentials(x.data, u.username));
        }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }

  function loadUsers() {
    return J.get('/api/v1/user-sites').then(function (l) {
      limits = (l && l.users) || {};
      return J.get('/api/v1/users');
    }).then(function (j) {
      if (!j || j.error) { return; }
      usersHost.textContent = '';
      j.users.forEach(function (u) {
        var r = el('div', 'jj-userrow jj-userrow4');
        var who = el('div', 'jj-compname2');
        who.appendChild(el('strong', '', u.username));
        who.appendChild(el('small', '', (u.disabled ? 'Disabled' : 'Active') + ' · ' + limitText(u)));
        r.appendChild(who);
        r.appendChild(el('span', 'jj-chkpill' + (u.role === 'admin' ? ' jj-role-admin' : ''), cap(u.role)));
        r.appendChild(el('span', 'jj-chkpill ' + (u.mfa ? 'jj-chk-ok' : 'jj-chk-warn'), u.mfa ? '2FA on' : 'No 2FA'));
        var act = el('div', 'jj-compacts');
        if (u.username !== me.username) {
          var wrap = el('span', 'fm-morewrap');
          var more = el('button', 'fm-btn fm-small fm-morebtn');
          more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + u.username); more.setAttribute('aria-haspopup', 'menu');
          more.innerHTML = MORE_ICON;
          more.addEventListener('click', function (ev) {
            ev.stopPropagation();
            if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
            J.menu(wrap, [
              { label: 'Change role…', run: function () { changeRole(u); } },
              u.role === 'admin' ? false : { label: 'Sites…', run: function () { changeSites(u); } },
              { label: u.disabled ? 'Enable' : 'Disable', run: function () { setDisabled(u, !u.disabled); } },
              null,
              { label: 'Reset sign-in…', danger: true, run: function () { resetUser(u); } }
            ].filter(function (x) { return x !== false; }));
          });
          wrap.appendChild(more); act.appendChild(wrap);
        } else { act.appendChild(el('span', 'jj-wpchip', 'You')); }
        r.appendChild(act);
        usersHost.appendChild(r);
      });
    });
  }

  // ---- Appearance (kept in this browser by theme.js) -------------------------------
  function appearanceCard() {
    var c = J.card('Appearance', 'This browser only');
    var T = window.JJTheme;
    var opts = [['dark', 'Dark'], ['light', 'Light'], ['system', 'Follow the system']];
    var seg = el('div', 'jj-seg');
    seg.setAttribute('role', 'radiogroup');
    seg.setAttribute('aria-label', 'Theme');
    var btns = opts.map(function (o, i) {
      var b = el('button', 'jj-segbtn', o[1]);
      b.type = 'button';
      b.setAttribute('role', 'radio');
      b.addEventListener('click', function () { pick(o[0]); });
      b.addEventListener('keydown', function (ev) {
        var d = ev.key === 'ArrowRight' || ev.key === 'ArrowDown' ? 1 : ev.key === 'ArrowLeft' || ev.key === 'ArrowUp' ? -1 : 0;
        if (!d) { return; }
        ev.preventDefault();
        var n = (i + d + opts.length) % opts.length;
        pick(opts[n][0]); btns[n].focus();
      });
      seg.appendChild(b);
      return b;
    });
    function show(cur) {
      btns.forEach(function (b, i) {
        var on = opts[i][0] === cur;
        b.classList.toggle('on', on);
        b.setAttribute('aria-checked', on ? 'true' : 'false');
        b.tabIndex = on ? 0 : -1;
      });
    }
    function pick(v) { if (T) { T.set(v); } show(v); }
    show(T ? T.get() : 'dark');
    c.appendChild(seg);
    return c;
  }

  // ---- Page ----------------------------------------------------------------------
  function build(a) {
    me = a;
    box.textContent = '';
    var forced = !!a.must_change;
    var bento = el('div', 'jj-bento jj-bento-rev');
    var side = el('div', 'jj-bento-side jj-fwside');
    var you = J.tile('lime', 'You', a.username, cap(a.role) + (forced ? ' · choose a new password to continue' : ''));
    you.querySelector('.jj-tn').classList.add('jj-tnsmall');
    side.appendChild(you);
    side.appendChild(passwordCard(forced));
    if (!forced) { side.appendChild(recoveryTile()); }
    side.appendChild(appearanceCard());
    var main = el('div', 'jj-bento-main');
    if (!forced) {
      sessCount = J.tile('yellow', 'Sessions', '–', 'places you are signed in');
      var sc = J.card('Sessions');
      signAll = el('button', 'fm-btn fm-small', 'Sign out all others');
      signAll.type = 'button'; signAll.hidden = true;
      signAll.addEventListener('click', function () {
        J.ask({ title: 'Sign out all other sessions?', text: 'Every other browser and device that is signed in to this account is signed out. This session stays.', confirm: 'Sign them out', danger: true }).then(function (ok) {
          if (ok) { send('POST', '/api/v1/account/sessions/revoke-others').then(loadSessions); }
        });
      });
      sc.querySelector('.jj-card-head').appendChild(signAll);
      sessHost = el('div', 'jj-wplist');
      sc.appendChild(sessHost);
      main.appendChild(passkeyCard());
      main.appendChild(sc);
      side.insertBefore(sessCount, side.children[1]);
      if (a.role === 'admin') {
        var uc = J.card('Users and access');
        var add = el('button', 'fm-btn fm-small', 'Add user');
        add.type = 'button'; add.addEventListener('click', addUser);
        uc.querySelector('.jj-card-head').appendChild(add);
        usersHost = el('div', 'jj-wplist');
        uc.appendChild(usersHost);
        main.appendChild(uc);
      }
    }
    bento.appendChild(side); bento.appendChild(main);
    box.appendChild(bento);
    if (!forced) { loadSessions(); loadPasskeys(); if (a.role === 'admin') { loadUsers(); sitesList(); } }
  }

  J.get('/api/v1/account').then(function (a) { if (a && !a.error) { build(a); } });
})();
