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

  load();
})();
