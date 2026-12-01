(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  var out = document.getElementById('new-token');
  var outText = document.getElementById('token-out');
  var sessions = document.getElementById('sessions');
  var users = document.getElementById('users');
  var me = null;

  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  function show(text) { outText.textContent = text; out.hidden = false; out.scrollIntoView(); }
  function send(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (r) { return r.json().catch(function () { return {}; }).then(function (j) { return { status: r.status, data: j }; }); });
  }
  function btn(label, fn, cls) {
    var b = J.el('button', cls || 'udnaj25', label);
    b.type = 'button';
    b.addEventListener('click', fn);
    return b;
  }
  function reauth(code) {
    return J.post('/api/v1/auth/reauth', { code: (code || '').trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }
  function ask(what) {
    var c = window.prompt('Authenticator code to ' + what + ':');
    return c ? reauth(c) : Promise.reject(new Error('Cancelled.'));
  }
  function credentials(d, who) {
    return 'Account: ' + who + '\nOne-time password: ' + d.password + '\nAuthenticator key: ' + d.secret +
      '\nSetup link: ' + d.otpauth + '\nRecovery codes:\n  ' + d.recovery_codes.join('\n  ') +
      '\n\nThe password must be changed at the first sign-in. This is shown once.';
  }

  document.getElementById('pw').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('');
    send('POST', '/api/v1/account/password', {
      current: document.getElementById('cur').value, 'new': document.getElementById('new').value
    }).then(function (r) {
      go.disabled = false;
      if (r.status !== 200) { say(r.data.error || 'Could not change the password.', true); return; }
      document.getElementById('pw').reset();
      say('Password changed. Your other sessions were signed out.');
      load();
    });
  });

  document.getElementById('regen').addEventListener('click', function () {
    say('');
    if (!window.confirm('Replace all recovery codes? The old ones stop working.')) { return; }
    reauth(document.getElementById('rcode').value).then(function () {
      return send('POST', '/api/v1/account/recovery');
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not create codes.'); }
      show('New recovery codes:\n  ' + r.data.codes.join('\n  '));
      document.getElementById('rcode').value = '';
    }).catch(function (err) { say(err.message, true); });
  });

  function ago(ts) {
    var s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
    if (s < 90) { return 'Just now'; }
    if (s < 5400) { return Math.round(s / 60) + ' min ago'; }
    return Math.round(s / 3600) + ' h ago';
  }

  function loadSessions() {
    return J.get('/api/v1/account/sessions').then(function (j) {
      if (!j || j.error) { return; }
      sessions.textContent = '';
      j.sessions.forEach(function (s) {
        var r = J.el('div', 'dbrow');
        r.appendChild(J.el('span', 'm', s.ip || 'unknown'));
        r.appendChild(J.el('span', 'u1j0d5d8', 'Signed in ' + J.when(s.created) + ' · active ' + ago(s.last_seen)));
        if (s.current) { r.appendChild(J.el('span', 'u1w93lvc', 'This session')); }
        else {
          r.appendChild(btn('Sign out', function () {
            send('DELETE', '/api/v1/account/sessions/' + encodeURIComponent(s.id)).then(loadSessions);
          }));
        }
        sessions.appendChild(r);
      });
      if (j.sessions.length > 1) {
        var all = btn('Sign out all other sessions', function () {
          send('POST', '/api/v1/account/sessions/revoke-others').then(loadSessions);
        });
        sessions.appendChild(all);
      }
    });
  }

  function loadUsers() {
    users.hidden = false;
    document.getElementById('users-head').hidden = false;
    return J.get('/api/v1/users').then(function (j) {
      if (!j || j.error) { return; }
      users.textContent = '';
      var add = J.el('div', 'dbrow');
      var name = J.el('input', 'field');
      name.placeholder = 'New username'; name.maxLength = 32; name.autocomplete = 'off';
      var rolebox = J.el('div', 'dbpick');
      var role = J.select(rolebox, {
        options: [{ value: 'viewer', label: 'Viewer' }, { value: 'operator', label: 'Operator' }, { value: 'admin', label: 'Admin' }],
        value: 'viewer', label: 'Role'
      });
      add.appendChild(name); add.appendChild(rolebox);
      add.appendChild(btn('Create user', function () {
        ask('create this user').then(function () {
          return send('POST', '/api/v1/users', { username: name.value.trim(), role: role.value() });
        }).then(function (r) {
          if (r.status !== 201) { throw new Error(r.data.error || 'Could not create the user.'); }
          show(credentials(r.data, name.value.trim()));
          loadUsers();
        }).catch(function (err) { say(err.message, true); });
      }, 'ua7n98 submit'));
      users.appendChild(add);
      j.users.forEach(function (u) {
        var r = J.el('div', 'dbrow');
        r.appendChild(J.el('span', 'ur0wsim', u.username));
        r.appendChild(J.el('span', 'u1x2kllo', u.role));
        r.appendChild(J.el('span', 'u1xn3lfm', u.disabled ? 'disabled' : 'active'));
        if (u.username !== me.username) {
          var rs = J.el('div', 'dbpick');
          var pick = J.select(rs, {
            options: [{ value: 'viewer', label: 'Viewer' }, { value: 'operator', label: 'Operator' }, { value: 'admin', label: 'Admin' }],
            value: u.role, label: 'Role'
          });
          r.appendChild(rs);
          var change = function (extra) {
            return function () {
              ask('change ' + u.username).then(function () {
                return send('POST', '/api/v1/users/' + encodeURIComponent(u.username), { role: pick.value(), disabled: extra === undefined ? u.disabled : extra });
              }).then(function (x) {
                if (x.status !== 200) { throw new Error(x.data.error || 'Could not update the user.'); }
                loadUsers();
              }).catch(function (err) { say(err.message, true); });
            };
          };
          r.appendChild(btn('Save role', change()));
          r.appendChild(btn(u.disabled ? 'Enable' : 'Disable', change(!u.disabled)));
          r.appendChild(btn('Reset sign-in', function () {
            if (!window.confirm('Replace the password, authenticator and recovery codes of ' + u.username + '?')) { return; }
            ask('reset ' + u.username).then(function () {
              return send('POST', '/api/v1/users/' + encodeURIComponent(u.username) + '/reset');
            }).then(function (x) {
              if (x.status !== 200) { throw new Error(x.data.error || 'Could not reset.'); }
              show(credentials(x.data, u.username));
            }).catch(function (err) { say(err.message, true); });
          }));
        }
        users.appendChild(r);
      });
    });
  }

  function load() {
    J.get('/api/v1/account').then(function (a) {
      if (!a || a.error) { return; }
      me = a;
      if (a.must_change) {
        say('Choose a new password to continue.', true);
        return;
      }
      loadSessions();
      if (a.role === 'admin') { loadUsers(); }
    });
  }
  load();
})();
