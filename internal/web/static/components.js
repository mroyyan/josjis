(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('list');
  var task = document.getElementById('task');
  var KIND = { webserver: 'Web server', runtime: 'Runtime', database: 'Database', tool: 'Tool' };
  var TUNABLE = { mariadb: 1, postgresql: 1, redis: 1 };
  var busy = false;
  var pending = null; // { id, name, verb } while waiting for a second factor code

  function render(components) {
    list.textContent = '';
    var ram = 0;
    components.forEach(function (c) {
      if (c.installed) { ram += c.ram_mb; }
      var row = J.el('div', 'u10oi5i5');
      var who = J.el('div', 'udrcskk');
      var nm = J.el('div', 'u1iedg5n', c.name);
      if (c.desc) { nm.title = c.desc; }
      who.appendChild(nm);
      who.appendChild(J.el('div', 'u5aig9x', KIND[c.kind] + (c.version ? ' · ' + c.version : '')));
      row.appendChild(who);
      row.appendChild(J.el('span', 'm u1fncgnk', '~' + c.ram_mb + ' MB'));
      row.appendChild(J.el('span', 'ueqye3s' + (c.installed ? '' : ' badge-off'), c.installed ? 'Installed' : 'Not installed'));
      var b = J.el('button', 'u1rx2uyq', c.installed ? 'Remove' : 'Install');
      b.type = 'button';
      b.disabled = busy;
      b.addEventListener('click', function () { start(c, c.installed ? 'remove' : 'install'); });
      row.appendChild(b);
      if (c.installed && TUNABLE[c.id]) {
        var st = J.el('button', 'u1rx2uyq', 'Settings');
        st.type = 'button';
        st.addEventListener('click', function () { settings(c); });
        row.appendChild(st);
      }
      list.appendChild(row);
    });
    document.getElementById('ram').textContent = '~' + ram + ' MB for installed components';
  }

  function load() {
    return J.get('/api/v1/components').then(function (j) {
      if (!j) { return; }
      if (j.error) { panel('Components', ['Could not load components. Is the agent running?'], null); return; }
      render(j.components);
    });
  }

  // The right-hand panel: a title, lines of text, and an optional footer.
  function panel(title, lines, footer) {
    task.textContent = '';
    var head = J.el('div', 'uuemq1v');
    var box = J.el('div', 'uckcaff');
    box.appendChild(J.el('div', 'u1siyic0', 'TASK'));
    box.appendChild(J.el('div', 'd u1rh9y8z', title));
    head.appendChild(box);
    task.appendChild(head);
    var body = J.el('div', 'm u1f4p4bc');
    lines.forEach(function (l) { body.appendChild(J.el('div', 'info', l)); });
    task.appendChild(body);
    if (footer) { task.appendChild(footer); }
  }

  function idle() {
    panel('Nothing running', [
      'Packages come from your distribution’s own repositories, verified by apt.',
      'Installing and removing need a fresh code from your authenticator app.',
      'Removing keeps configuration and data.'
    ], null);
  }

  function ask(c, verb, note) {
    pending = { c: c, verb: verb };
    var foot = J.el('form', 'u1cxzyxz');
    foot.appendChild(J.el('span', 'uc0ikkh', note || 'Enter the current code from your authenticator app.'));
    var input = J.el('input', 'codein');
    input.inputMode = 'numeric'; input.autocomplete = 'one-time-code'; input.maxLength = 8; input.placeholder = '000000';
    input.setAttribute('aria-label', 'Authenticator code');
    var go = J.el('button', 'ufhhxny', (verb === 'install' ? 'Install ' : 'Remove ') + c.name);
    go.type = 'submit';
    foot.appendChild(input); foot.appendChild(go);
    foot.addEventListener('submit', function (e) {
      e.preventDefault();
      go.disabled = true;
      J.post('/api/v1/auth/reauth', { code: input.value.trim() }).then(function (r) {
        if (r.status === 200) { run(c, verb); return; }
        go.disabled = false;
        panel((verb === 'install' ? 'Install ' : 'Remove ') + c.name, ['That code was not accepted.', 'A code that was just used cannot be used again: wait for the next one.'], foot);
        input.value = ''; input.focus();
      });
    });
    panel((verb === 'install' ? 'Install ' : 'Remove ') + c.name, [
      verb === 'install' ? 'Installs ' + c.name + ' from the distribution repositories.' : 'Removes ' + c.name + '. Its configuration and data are kept.'
    ], foot);
    input.focus();
  }

  // Settings: what this server's size recommends for a database, whether it
  // is in place, and a button to apply it (needs a fresh code, like every change).
  function settings(c) {
    J.get('/api/v1/tuning').then(function (t) {
      if (!t || t.error) { panel(c.name + ' settings', ['Could not read the recommended settings.'], null); return; }
      var target = (t.targets || []).filter(function (x) { return x.component === c.id; })[0];
      if (!target) { panel(c.name + ' settings', ['No settings are managed for this component.'], null); return; }
      var lines = [
        'This server: ' + t.ram_mb + ' MB of memory, ' + t.cpus + ' CPU' + (t.cpus === 1 ? '' : 's') + ' (profile: ' + t.profile + ').',
        target.changed ? 'The recommended settings are not in place yet.' : 'The recommended settings are in place.',
        'File: ' + (target.path || '-')
      ];
      (target.desired || '').split('\n').forEach(function (l) { if (l && l.charAt(0) !== '#') { lines.push(l); } });
      var foot = null;
      if (target.changed) {
        foot = J.el('form', 'u1cxzyxz');
        foot.appendChild(J.el('span', 'uc0ikkh', 'Applying restarts ' + c.name + ' for a moment. Enter the current code from your authenticator app.'));
        var input = J.el('input', 'codein');
        input.inputMode = 'numeric'; input.autocomplete = 'one-time-code'; input.maxLength = 8; input.placeholder = '000000';
        input.setAttribute('aria-label', 'Authenticator code');
        var go = J.el('button', 'ufhhxny', 'Apply recommended');
        go.type = 'submit';
        foot.appendChild(input); foot.appendChild(go);
        foot.addEventListener('submit', function (e) {
          e.preventDefault();
          go.disabled = true;
          J.post('/api/v1/auth/reauth', { code: input.value.trim() }).then(function (r) {
            if (r.status !== 200) { go.disabled = false; input.value = ''; panel(c.name + ' settings', ['That code was not accepted.', 'A code that was just used cannot be used again: wait for the next one.'].concat(lines), foot); return; }
            return J.post('/api/v1/tuning/' + encodeURIComponent(c.id) + '/apply').then(function (a) {
              if (a.status !== 200) { panel(c.name + ' settings', [a.data.error || 'It could not be applied.'], null); return; }
              settings(c);
            });
          });
        });
      }
      panel(c.name + ' settings', lines, foot);
    });
  }

  function start(c, verb) { if (!busy) { run(c, verb); } }

  function run(c, verb, force) {
    J.post('/api/v1/components/' + encodeURIComponent(c.id) + '/' + verb, force ? { force: true } : undefined).then(function (r) {
      if (r.status === 403 && r.data.code === 'reauth_required') { ask(c, verb); return; }
      if (r.status !== 202) { panel(c.name, [r.data.error || 'Could not start the task.'], null); return; }
      busy = true;
      panel((verb === 'install' ? 'Installing ' : 'Removing ') + c.name, ['Running. This can take a few minutes.'], null);
      load();
      poll(r.data.job, c, verb);
    });
  }

  function poll(id, c, verb) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { poll(id, c, verb); }, 2000); return; }
      busy = false;
      var title = c.name + (verb === 'install' ? ' installed' : ' removed');
      if (!j || j.state !== 'ok') { title = c.name + ' failed'; }
      var msg = j && j.state === 'ok' ? 'Done.' : ((j && j.error) || 'The task did not finish.');
      var foot = null;
      if (verb === 'install' && j && j.state === 'failed' && /^not enough memory/.test(msg)) {
        foot = J.el('div', 'ufhhxny');
        var any = J.el('button', 'ufhhxny', 'Install anyway');
        any.type = 'button';
        any.addEventListener('click', function () { run(c, verb, true); });
        foot.appendChild(any);
      }
      panel(title, [msg], foot);
      load();
    });
  }

  idle();
  load();
})();
