(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  function reauth(code) {
    return J.post('/api/v1/auth/reauth', { code: code }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }
  function btn(label, fn) { var b = J.el('button', 'udnaj25', label); b.type = 'button'; b.addEventListener('click', fn); return b; }

  function select(name) {
    return J.post('/api/v1/servers/select', { name: name }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not switch.'); }
      window.location.assign('/');
    }).catch(function (e) { say(e.message, true); });
  }

  function row(name, sub, active, extra) {
    var r = J.el('div', 'frow');
    r.appendChild(J.el('span', 'fn', name));
    r.appendChild(J.el('span', 'fm', sub));
    if (active) { r.appendChild(J.el('span', 'u1w93lvc', 'Managing now')); }
    else { r.appendChild(btn('Manage', function () { select(name === 'This server' ? 'local' : name); })); }
    if (extra) { r.appendChild(extra); }
    return r;
  }

  function load() {
    return J.get('/api/v1/servers').then(function (j) {
      var list = document.getElementById('list');
      if (!j) { return; }
      list.textContent = '';
      if (j.error) { list.appendChild(J.el('div', 'u1qazhe3', 'Could not load.')); return; }
      document.getElementById('pfp').textContent = j.panel_fingerprint || 'not available';
      list.appendChild(row('This server', 'the one this panel runs on', j.selected === 'local'));
      j.servers.forEach(function (s) {
        var rm = btn('Remove', function () {
          var c = window.prompt('Remove ' + s.name + ' from this panel? Its sites keep running. Authenticator code:');
          if (!c) { return; }
          reauth(c.trim()).then(function () {
            return fetch('/api/v1/servers/' + encodeURIComponent(s.name), { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' } });
          }).then(function (r) { if (!r.ok) { throw new Error('Could not remove it.'); } load(); }).catch(function (e) { say(e.message, true); });
        });
        list.appendChild(row(s.name, s.addr, j.selected === s.name, rm));
      });
      if (!j.enabled) { list.appendChild(J.el('div', 'u1qazhe3', 'Managing other servers is not available in this panel.')); }
    });
  }

  document.getElementById('add').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('Connecting…');
    reauth(document.getElementById('scode').value.trim()).then(function () {
      return J.post('/api/v1/servers', {
        name: document.getElementById('sname').value.trim(), addr: document.getElementById('saddr').value.trim(),
        fingerprint: document.getElementById('sfp').value.trim()
      });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the server.'); }
      document.getElementById('add').reset();
      say('Added. Press Manage to switch to it.');
      return load();
    }).catch(function (err) { say(err.message, true); }).then(function () { go.disabled = false; });
  });

  // Entry-server failover: a floating address two servers share.
  function floating() {
    var list = document.getElementById('list');
    var box = J.el('div', 'infrow');
    box.appendChild(J.el('div', 't', 'Floating address (keep the entry server reachable)'));
    box.appendChild(J.el('div', 'd', 'Two servers share one address. The primary holds it; if its web server stops, the secondary takes it over within seconds. Do this on both servers with the same address, router id and secret, one as primary and one as secondary. Needs Keepalived from Components, and both servers on one network.'));
    var st = J.el('div', 'd', '');
    box.appendChild(st);
    var form = J.el('div', 'tform');
    var ifaceHost = J.el('div', 'scopes');
    var addr = J.el('input', 'field'); addr.placeholder = 'Floating address, e.g. 10.0.0.100/24'; addr.autocomplete = 'off';
    var rid = J.el('input', 'field'); rid.placeholder = 'Router id 1-255 (same on both)'; rid.inputMode = 'numeric';
    var roleHost = J.el('div', 'scopes');
    var secret = J.el('input', 'field'); secret.placeholder = 'Shared secret, 8 letters or digits (same on both)'; secret.autocomplete = 'off'; secret.maxLength = 8;
    var code = J.el('input', 'field'); code.placeholder = 'Authenticator code'; code.inputMode = 'numeric'; code.autocomplete = 'one-time-code';
    var msg2 = J.el('div', 'u1qazhe3', '');
    var gen = J.el('button', 'ua7n98 submit', 'Generate a secret'); gen.type = 'button';
    gen.addEventListener('click', function () {
      var a = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789', out = '', b = new Uint8Array(8);
      crypto.getRandomValues(b);
      for (var i = 0; i < 8; i++) { out += a[b[i] % a.length]; }
      secret.value = out;
    });
    var apply = J.el('button', 'ua7n98 submit', 'Turn on'); apply.type = 'button';
    var off = J.el('button', 'ua7n98 submit', 'Turn off'); off.type = 'button';
    var ifacePick = null, rolePick = J.select(roleHost, { options: [{ value: 'primary', label: 'Primary (holds the address)' }, { value: 'secondary', label: 'Secondary (takes over)' }], value: 'primary', label: 'Role' });
    [ifaceHost, addr, rid, roleHost, secret, gen, code, msg2, apply, off].forEach(function (e) { form.appendChild(e); });
    box.appendChild(form);
    list.parentNode.appendChild(box);

    function say2(t, bad) { msg2.textContent = t || ''; msg2.classList.toggle('err', !!(t && bad)); }
    function refresh() {
      return J.get('/api/v1/vip').then(function (j) {
        if (!j || j.error) { st.textContent = j && j.error === 403 ? 'Only administrators can change this.' : ''; return; }
        var names = Object.keys(j.interfaces || {});
        ifaceHost.textContent = '';
        ifacePick = J.select(ifaceHost, { options: names.map(function (n) { return { value: n, label: n + ' (' + j.interfaces[n].join(', ') + ')' }; }), value: j.interface || names[0] || '', label: 'Network interface' });
        st.textContent = !j.installed ? 'Keepalived is not installed: install it from Components first.'
          : j.configured ? 'On: ' + j.address + ' on ' + j.interface + ' as ' + j.role + '. Service ' + j.service + (j.holds_address ? '; this server holds the address now.' : '; the other server holds the address now.')
          : 'Off.';
      });
    }
    function send(body) {
      var c = code.value.trim();
      J.post('/api/v1/auth/reauth', { code: c }).then(function (r) {
        if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
        return J.post('/api/v1/vip', body);
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
        code.value = ''; say2(body.enabled ? 'Turned on.' : 'Turned off.'); return refresh();
      }).catch(function (e) { say2(e.message, true); });
    }
    apply.addEventListener('click', function () {
      say2('');
      send({ enabled: true, interface: ifacePick ? ifacePick.value() : '', address: addr.value.trim(), router_id: parseInt(rid.value, 10) || 0, role: rolePick.value(), secret: secret.value.trim() });
    });
    off.addEventListener('click', function () { say2(''); send({ enabled: false }); });
    refresh();
  }

  // Copy a site to another server.
  function copySite() {
    var list = document.getElementById('list');
    var box = J.el('div', 'infrow');
    box.appendChild(J.el('div', 't', 'Copy a site to another server'));
    box.appendChild(J.el('div', 'd', 'Copies the site\'s files and, for WordPress, its database. The copy is built from scratch on the target: it never replaces a site that already exists there, and the original stays where it is. PHP and static sites; install the same components (web server, PHP, MariaDB) on the target first.'));
    var form = J.el('div', 'tform');
    var fromHost = J.el('div', 'scopes'), toHost = J.el('div', 'scopes');
    var dom = J.el('input', 'field'); dom.placeholder = 'Site, e.g. blog.example.com'; dom.autocomplete = 'off'; dom.spellcheck = false;
    var code = J.el('input', 'field'); code.placeholder = 'Authenticator code'; code.inputMode = 'numeric'; code.autocomplete = 'one-time-code';
    var msg3 = J.el('div', 'u1qazhe3', '');
    var go = J.el('button', 'ua7n98 submit', 'Copy the site'); go.type = 'button';
    [fromHost, toHost, dom, code, msg3, go].forEach(function (e) { form.appendChild(e); });
    box.appendChild(form);
    list.parentNode.appendChild(box);
    var fromPick = null, toPick = null;
    function say3(t, bad) { msg3.textContent = t || ''; msg3.classList.toggle('err', !!(t && bad)); }
    J.get('/api/v1/servers').then(function (j) {
      if (!j || j.error) { return; }
      var opts = [{ value: 'local', label: 'This server' }].concat(j.servers.map(function (s) { return { value: s.name, label: s.name }; }));
      fromPick = J.select(fromHost, { options: opts, value: 'local', label: 'From' });
      toPick = J.select(toHost, { options: opts, value: opts.length > 1 ? opts[1].value : 'local', label: 'To' });
    });
    function poll(id) {
      J.get('/api/v1/jobs/' + id).then(function (j) {
        if (j && j.state === 'running') { setTimeout(function () { poll(id); }, 2500); return; }
        go.disabled = false;
        say3(j && j.state === 'ok' ? 'Done. Point the site\'s DNS at the new server when you are ready.' : ((j && j.error) || 'The copy did not finish.'), !(j && j.state === 'ok'));
      });
    }
    go.addEventListener('click', function () {
      say3(''); go.disabled = true;
      J.post('/api/v1/auth/reauth', { code: code.value.trim() }).then(function (r) {
        if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
        return J.post('/api/v1/transfers', { from: fromPick ? fromPick.value() : 'local', to: toPick ? toPick.value() : 'local', domain: dom.value.trim() });
      }).then(function (r) {
        if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
        code.value = ''; say3('Copying…'); poll(r.data.job);
      }).catch(function (e) { say3(e.message, true); go.disabled = false; });
    });
  }

  load();
  floating();
  copySite();
})();
