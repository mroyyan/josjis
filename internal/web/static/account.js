// Account: your password and recovery codes, your sessions, and (for administrators) everyone's access.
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
    var main = el('div', 'jj-bento-main');
    if (!forced) {
      sessCount = J.tile('yellow', 'Sessions', '–', 'places you are signed in');
      var sc = J.card('Sessions');
      signAll = el('button', 'fm-btn fm-small', 'Sign out all others');
      signAll.type = 'button'; signAll.hidden = true;
      signAll.addEventListener('click', function () { send('POST', '/api/v1/account/sessions/revoke-others').then(loadSessions); });
      sc.querySelector('.jj-card-head').appendChild(signAll);
      sessHost = el('div', 'jj-wplist');
      sc.appendChild(sessHost);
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
    if (!forced) { loadSessions(); if (a.role === 'admin') { loadUsers(); sitesList(); } }
  }

  J.get('/api/v1/account').then(function (a) { if (a && !a.error) { build(a); } });
})();
