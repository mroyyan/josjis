(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('dbs');
  var msg = document.getElementById('msg');
  var secret = document.getElementById('secret');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  var ENGINES = [{ value: 'postgresql', label: 'PostgreSQL' }, { value: 'mariadb', label: 'MariaDB' }, { value: 'mongodb', label: 'MongoDB' }];
  var enginePick = J.select(document.getElementById('engine'), {
    options: ENGINES,
    value: 'postgresql', label: 'Engine'
  });
  var LABEL = { postgresql: 'PostgreSQL', mariadb: 'MariaDB', mongodb: 'MongoDB' };
  var PILL = { postgresql: 'u1tddcuo', mariadb: 'u157t3k7', mongodb: 'u1tddcuo' };
  // MongoDB holds documents, not SQL: no Adminer for it.
  var SQL = { postgresql: 1, mariadb: 1 };

  function sizeText(n) { return !n ? '–' : n < 1048576 ? Math.max(1, Math.round(n / 1024)) + ' KB' : n < 1073741824 ? (n / 1048576).toFixed(n < 10485760 ? 1 : 0) + ' MB' : (n / 1073741824).toFixed(1) + ' GB'; }
  var PORT = { postgresql: 5432, mariadb: 3306, mongodb: 27017 };
  function address(d) {
    if (d.engine === 'mongodb') { return 'mongodb://' + d.user + ':PASSWORD@127.0.0.1:27017/' + d.name + '?authSource=' + d.name; }
    return (d.engine === 'postgresql' ? 'postgresql' : 'mysql') + '://' + d.user + ':PASSWORD@127.0.0.1:' + PORT[d.engine] + '/' + d.name;
  }

  // A dialog with a title, a body and the usual X.
  function modal(title, build) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask jj-dbmodal';
    var form = J.el('div');
    form.appendChild(J.el('h2', 'd jj-dtitle', title));
    build(form, function () { dlg.close(); });
    var x = J.el('button', 'jj-dclose');
    x.type = 'button';
    x.setAttribute('aria-label', 'Close');
    x.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    x.addEventListener('click', function () { dlg.close(); });
    dlg.appendChild(x); dlg.appendChild(form);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    document.body.appendChild(dlg);
    dlg.showModal();
    return dlg;
  }

  function copy(text) {
    J.copyText(text).then(function (ok) { if (ok) { J.toast('Copied.'); } else { J.toast('Copying is blocked by the browser. Select the text and copy it by hand.', true); } });
  }

  function valueRow(parent, label, value, secret) {
    var r = J.el('div', 'jj-vrow');
    r.appendChild(J.el('span', 'jj-vlabel', label));
    r.appendChild(J.el('span', 'jj-vvalue' + (secret ? ' secret' : ''), value));
    var c = J.el('button', 'fm-btn fm-small jj-vcopy', 'Copy');
    c.type = 'button';
    c.setAttribute('aria-label', 'Copy ' + label);
    c.addEventListener('click', function () { copy(value); });
    r.appendChild(c);
    parent.appendChild(r);
  }

  function details(d) {
    modal(d.name, function (body) {
      valueRow(body, 'Engine', LABEL[d.engine], false);
      valueRow(body, 'Host', '127.0.0.1', false);
      valueRow(body, 'Port', String(PORT[d.engine]), false);
      valueRow(body, 'Database', d.name, false);
      valueRow(body, 'User', d.user, false);
      valueRow(body, 'Address', address(d), false);
      body.appendChild(J.el('p', 'jj-dtext', 'The database listens on this server only. The password is not kept anywhere, so it cannot be shown again; reset it to get a new one.'));
    });
  }

  function resetPassword(d) {
    modal('Reset password', function (body, close) {
      body.appendChild(J.el('p', 'jj-dtext', 'Gives ' + d.user + ' a new random password. The old one stops working at once, so update whatever connects to ' + d.name + ' (for example a site’s configuration) with the new one.'));
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Reset password');
      go.type = 'button';
      body.appendChild(go);
      go.addEventListener('click', function () {
        go.disabled = true;
        J.withCode(function () { return J.post('/api/v1/databases/' + encodeURIComponent(d.engine) + '/' + encodeURIComponent(d.name) + '/password'); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not change the password.'); }
          close();
          modal('New password', function (b2) {
            valueRow(b2, 'User', r.data.user, false);
            valueRow(b2, 'Password', r.data.password, true);
            b2.appendChild(J.el('p', 'jj-dtext', 'Copy the password now. It is not shown again.'));
          });
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
    });
  }

  function backUp(d) {
    J.post('/api/v1/backups', { scope: 'database', engine: d.engine, name: d.name }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the backup.'); }
      J.toast('Backup of ' + d.name + ' started. It will appear under Backups.');
    }).catch(function (e) { J.toast(e.message, true); });
  }

  // A half-hour session in Adminer, in a new tab. The tab opens once the code
  // has been accepted and the session is ready, so it never sits blank.
  function browse(d) {
    J.modal('Browse ' + d.name, function (body, close) {
      body.appendChild(J.el('p', 'jj-dtext', 'Opens Adminer in a new tab for this database only, for half an hour. It signs in with a temporary database user that is removed when the session ends, and it runs apart from the panel: nothing in it can reach your panel session.'));
      var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Open Adminer'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          msg.textContent = 'Starting…';
          return J.withCode(function () { return J.post('/api/v1/databases/' + encodeURIComponent(d.engine) + '/' + encodeURIComponent(d.name) + '/adminer'); });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not start Adminer.'); }
          close();
          var tab = window.open(r.data.url, '_blank');
          if (tab) { tab.opener = null; return; }
          J.modal('Open Adminer', function (b2, close2) {
            b2.appendChild(J.el('p', 'jj-dtext', 'Your browser blocked the new tab. The session is ready.'));
            var a = J.el('a', 'fm-btn fm-primary jj-addgo', 'Open Adminer'); a.href = r.data.url; a.target = '_blank'; a.rel = 'noopener noreferrer';
            a.addEventListener('click', function () { setTimeout(close2, 0); });
            b2.appendChild(a);
          });
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  function row(d) {
    var r = J.el('div', 'u142hgjw');
    r.appendChild(J.el('span', 'm uqzbafi', d.name));
    var e = J.el('span', 'ue1ce9j');
    e.appendChild(J.el('span', PILL[d.engine], LABEL[d.engine]));
    r.appendChild(e);
    r.appendChild(J.el('span', 'u1jo41il', sizeText(d.size)));
    r.appendChild(J.el('span', 'm u1ud5odw', d.user));
    r.appendChild(J.el('span', 'utt8ebd', J.when(d.created)));
    var act = J.el('span', 'utn8gi0');
    var wrap = J.el('span', 'fm-morewrap');
    var more = J.el('button', 'fm-btn fm-small fm-morebtn');
    more.type = 'button';
    more.setAttribute('aria-label', 'More for ' + d.name);
    more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { J.menu(wrap, []); document.body.click(); return; }
      var items = [{ label: 'Connection details', run: function () { details(d); } }];
      if (SQL[d.engine]) { items.push({ label: 'Browse data…', run: function () { browse(d); } }); }
      items.push({ label: 'Reset password…', run: function () { resetPassword(d); } },
        { label: 'Back up now', run: function () { backUp(d); } },
        null,
        { label: 'Delete…', danger: true, run: function () { drop(d); } });
      J.menu(wrap, items);
    });
    wrap.appendChild(more);
    act.appendChild(wrap);
    r.appendChild(act);
    return r;
  }

  function load() {
    return J.get('/api/v1/databases').then(function (j) {
      if (!j) { return; }
      box.textContent = '';
      if (j.error) {
        J.listState(box, true);
        box.appendChild(J.emptyState(j.error === 403 ? 'Only operators and administrators can see databases' : 'Databases could not be loaded', j.error === 403 ? '' : 'Is the agent running, and is a database installed (Components)?', j.error === 403 ? null : { label: 'Open Components', href: '/components' }));
        return;
      }
      if (!j.databases.length) {
        J.listState(box, true);
        box.appendChild(J.emptyState('No databases yet', 'Create one for a website or an app. The panel makes a user with a random password.', { label: 'Add database', onClick: function () { var b = document.getElementById('open-create'); if (b) { b.click(); } } }));
        return;
      }
      J.listState(box, false);
      J.paginate(box, j.databases, function (d) { return row(d); }, { rowHeight: 60 });
    });
  }

  function withCode(_c, fn) { return J.withCode(fn); }

  // Creating a database is a dialog; the page's own form (still in the markup) stays hidden.
  var oldBox = document.getElementById('create-box');
  if (oldBox) { oldBox.hidden = true; }
  document.getElementById('open-create').addEventListener('click', function (e) {
    e.preventDefault();
    modal('Create database', function (body, close) {
      var engHost = J.el('div', 'scopes');
      var eng = J.select(engHost, { options: ENGINES, value: 'postgresql', label: 'Engine' });
      var er = J.el('div', 'jj-frow'); er.appendChild(J.el('label', 'jj-flabel', 'Engine')); er.appendChild(engHost); body.appendChild(er);
      var name = J.el('input', 'field');
      name.placeholder = 'shop'; name.autocomplete = 'off'; name.spellcheck = false; name.maxLength = 32;
      var nr = J.el('div', 'jj-frow'); nr.appendChild(J.el('label', 'jj-flabel', 'Name')); nr.appendChild(name);
      nr.appendChild(J.el('div', 'jj-fhint', '2 to 32 lowercase letters, digits or underscores. A user with the same name is made, with a random password.'));
      body.appendChild(nr);
      var msgEl = J.el('div', 'jj-dmsg'); msgEl.setAttribute('role', 'alert'); body.appendChild(msgEl);
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Create database');
      go.type = 'button';
      body.appendChild(go);
      function create() {
        if (!name.value.trim()) { msgEl.textContent = 'Type a name first.'; name.focus(); return; }
        go.disabled = true; msgEl.textContent = '';
        var payload = { engine: eng.value(), name: name.value.trim() };
        J.withCode(function () { return J.post('/api/v1/databases', payload); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not create the database.'); }
          close();
          modal('Database created', function (b2) {
            valueRow(b2, 'Database', r.data.name, false);
            valueRow(b2, 'User', r.data.user, false);
            valueRow(b2, 'Password', r.data.password, true);
            b2.appendChild(J.el('p', 'jj-dtext', 'Copy the password now. It is not shown again.'));
          });
          return load();
        }).catch(function (err) { go.disabled = false; if (err.message !== 'Cancelled.') { msgEl.textContent = err.message; } });
      }
      go.addEventListener('click', create);
      name.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') { ev.preventDefault(); create(); } });
      setTimeout(function () { name.focus(); }, 0);
    });
  });

  function drop(d) {
    modal('Delete ' + d.name + '?', function (body, close) {
      body.appendChild(J.el('p', 'jj-dtext', 'The database and its user are removed for good, with all the data in it. Type the name to confirm.'));
      var typed = J.el('input', 'field');
      typed.placeholder = d.name; typed.autocomplete = 'off'; typed.spellcheck = false;
      body.appendChild(typed);
      var msgEl = J.el('div', 'jj-dmsg'); msgEl.setAttribute('role', 'alert'); body.appendChild(msgEl);
      var go = J.el('button', 'fm-btn jj-addgo fm-danger', 'Delete database');
      go.type = 'button';
      body.appendChild(go);
      go.addEventListener('click', function () {
        if (typed.value !== d.name) { msgEl.textContent = 'The name does not match, so nothing was deleted.'; return; }
        go.disabled = true;
        J.withCode(function () { return J.post('/api/v1/databases/' + encodeURIComponent(d.engine) + '/' + encodeURIComponent(d.name) + '/drop', { confirm: typed.value }); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete the database.'); }
          close(); J.toast('Deleted ' + d.name + '.'); return load();
        }).catch(function (err) { go.disabled = false; if (err.message !== 'Cancelled.') { msgEl.textContent = err.message; } });
      });
      setTimeout(function () { typed.focus(); }, 0);
    });
  }

  load();
})();
