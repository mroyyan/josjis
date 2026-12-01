(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('dbs');
  var msg = document.getElementById('msg');
  var secret = document.getElementById('secret');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  var enginePick = J.select(document.getElementById('engine'), {
    options: [{ value: 'postgresql', label: 'PostgreSQL' }, { value: 'mariadb', label: 'MariaDB' }],
    value: 'postgresql', label: 'Engine'
  });
  var LABEL = { postgresql: 'PostgreSQL', mariadb: 'MariaDB' };
  var PILL = { postgresql: 'u1tddcuo', mariadb: 'u157t3k7' };

  function row(d) {
    var r = J.el('div', 'u142hgjw');
    r.appendChild(J.el('span', 'm uqzbafi', d.name));
    var e = J.el('span', 'ue1ce9j');
    e.appendChild(J.el('span', PILL[d.engine], LABEL[d.engine]));
    r.appendChild(e);
    r.appendChild(J.el('span', 'u1jo41il', '–'));
    r.appendChild(J.el('span', 'm u1ud5odw', d.user));
    r.appendChild(J.el('span', 'utt8ebd', J.when(d.created)));
    var act = J.el('span', 'utn8gi0');
    var del = J.el('button', 'ulgxln3 iconbtn', 'Delete');
    del.type = 'button';
    del.addEventListener('click', function () { drop(d); });
    act.appendChild(del);
    r.appendChild(act);
    return r;
  }

  function load() {
    return J.get('/api/v1/databases').then(function (j) {
      if (!j) { return; }
      box.textContent = '';
      if (j.error) { box.appendChild(J.el('div', 'uz70www empty', j.error === 403 ? 'Only operators and administrators can see databases.' : 'Could not load databases. Is the agent running?')); return; }
      if (!j.databases.length) { box.appendChild(J.el('div', 'uz70www empty', 'No databases created by the panel yet.')); }
      j.databases.forEach(function (d) { box.appendChild(row(d)); });
    });
  }

  function withCode(code, fn) {
    return J.post('/api/v1/auth/reauth', { code: code }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return fn();
    });
  }

  document.getElementById('open-create').addEventListener('click', function (e) {
    e.preventDefault();
    var b = document.getElementById('create-box');
    b.hidden = !b.hidden;
    if (!b.hidden) { document.getElementById('dbname').focus(); }
  });

  document.getElementById('create').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say(''); secret.hidden = true;
    withCode(document.getElementById('dbcode').value.trim(), function () {
      return J.post('/api/v1/databases', { engine: enginePick.value(), name: document.getElementById('dbname').value.trim() });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not create the database.'); }
      secret.textContent = 'Created ' + r.data.name + '\nUser: ' + r.data.user + '\nPassword: ' + r.data.password + '\nCopy the password now. It is not shown again.';
      secret.hidden = false;
      document.getElementById('create').reset();
      enginePick.reset();
      go.disabled = false;
      return load();
    }).catch(function (err) { say(err.message, true); go.disabled = false; });
  });

  function drop(d) {
    var typed = window.prompt('Delete ' + d.name + ' and its data permanently? Type the name to confirm:');
    if (typed !== d.name) { return; }
    var code = window.prompt('Enter the current code from your authenticator app:');
    if (!code) { return; }
    withCode(code.trim(), function () {
      return J.post('/api/v1/databases/' + encodeURIComponent(d.engine) + '/' + encodeURIComponent(d.name) + '/drop', { confirm: typed });
    }).then(function (r) {
      if (r.status !== 200) { window.alert(r.data.error || 'Could not delete the database.'); return; }
      load();
    }).catch(function (err) { window.alert(err.message); });
  }

  load();
})();
