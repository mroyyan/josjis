(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  var banner = document.getElementById('banner');
  var timer = null;
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }

  var protoPick = J.select(document.getElementById('proto'), {
    options: [{ value: 'tcp', label: 'TCP' }, { value: 'udp', label: 'UDP' }], value: 'tcp', label: 'Protocol'
  });

  function request(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (r) { return r.json().catch(function () { return {}; }).then(function (d) { return { status: r.status, data: d }; }); });
  }
  function withCode(code, fn) {
    return J.post('/api/v1/auth/reauth', { code: code }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return fn();
    });
  }
  function ask(t) { var c = window.prompt(t || 'Enter the current code from your authenticator app:'); return c ? c.trim() : ''; }

  function ruleRow(r, removable) {
    var row = J.el('div', 'uax1kce');
    row.appendChild(J.el('span', 'm uhgjiqk', String(r.port)));
    row.appendChild(J.el('span', 'uj9c54s', r.label + ' (' + r.proto.toUpperCase() + ')'));
    row.appendChild(J.el('span', 'm u1ok3b3a', r.source || 'Anywhere'));
    row.appendChild(J.el('span', 'u1iqeskc', 'Allow'));
    if (removable) {
      var b = J.el('button', 'u1dypf0i iconbtn envlink', 'Remove');
      b.type = 'button';
      b.addEventListener('click', function () {
        var c = ask('Remove this rule? Enter the current code from your authenticator app:');
        if (!c) { return; }
        withCode(c, function () { return request('DELETE', '/api/v1/firewall/rules/' + encodeURIComponent(r.id)); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not remove the rule.'); }
          load();
        }).catch(function (e) { say(e.message, true); });
      });
      row.appendChild(b);
    }
    return row;
  }

  function render(j) {
    var shown = j.pending ? j.pending : j;
    var enabled = shown.enabled;
    document.getElementById('fw-state').textContent = j.installed ? (enabled ? 'Active' : 'Off') : 'Not installed';
    document.getElementById('fw-sub').textContent = j.installed
      ? (enabled ? 'Default deny · ' + shown.rules.length + ' rules' : 'Everything is reachable. Turn it on after adding the rules you need.')
      : 'Install nftables from Components first.';
    document.getElementById('ssh').textContent = j.ssh_ports.join(', ');
    document.getElementById('pend').textContent = j.pending ? 'Waiting' : 'None';
    var box = document.getElementById('rules');
    box.textContent = '';
    var ssh = { port: j.ssh_ports.join(', '), label: 'SSH (always allowed)', proto: 'tcp', source: '' };
    box.appendChild(ruleRow(ssh, false));
    shown.rules.forEach(function (r) { box.appendChild(ruleRow(r, true)); });
    var tg = document.getElementById('toggle');
    if (!tg) {
      tg = J.el('button', 'field submit fwtoggle', '');
      tg.id = 'toggle'; tg.type = 'button';
      box.parentNode.insertBefore(tg, box);
      tg.addEventListener('click', function () {
        var on = !tg.getAttribute('data-on');
        var c = ask((on ? 'Turn the firewall on' : 'Turn the firewall off') + '. Enter the current code from your authenticator app:');
        if (!c) { return; }
        withCode(c, function () { return request('POST', '/api/v1/firewall/' + (on ? 'enable' : 'disable')); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not change the firewall.'); }
          load();
        }).catch(function (e) { say(e.message, true); });
      });
    }
    tg.textContent = enabled ? 'Turn firewall off' : 'Turn firewall on';
    if (enabled) { tg.removeAttribute('data-on'); } else { tg.setAttribute('data-on', '1'); }
    tg.hidden = !j.installed;
    pendingBanner(j.pending);
  }

  function pendingBanner(p) {
    if (timer) { clearInterval(timer); timer = null; }
    banner.hidden = !p;
    if (!p) { return; }
    banner.textContent = '';
    var t = J.el('span', 'fwtext', '');
    var ok = J.el('button', 'ufhhxny', 'Keep this change');
    ok.type = 'button';
    var undo = J.el('button', 'u17sa425', 'Undo');
    undo.type = 'button';
    banner.appendChild(t); banner.appendChild(ok); banner.appendChild(undo);
    function tick() {
      var left = p.expires - Math.floor(Date.now() / 1000);
      if (left <= 0) { clearInterval(timer); timer = null; load(); return; }
      t.textContent = 'This change is live. If you can still reach the panel, keep it. It is undone automatically in ' + left + ' s.';
    }
    tick(); timer = setInterval(tick, 1000);
    ok.addEventListener('click', function () {
      request('POST', '/api/v1/firewall/confirm').then(function (x) {
        if (x.status !== 200) { say(x.data.error || 'Could not confirm.', true); return; }
        say('Kept. It will also load at boot.'); load();
      });
    });
    undo.addEventListener('click', function () {
      request('POST', '/api/v1/firewall/cancel').then(function () { say('Undone.'); load(); });
    });
  }

  function load() {
    return J.get('/api/v1/firewall').then(function (j) {
      if (!j) { return; }
      if (j.error) { say('Could not read the firewall. Is the agent running?', true); return; }
      render(j);
    });
  }

  document.getElementById('add-open').addEventListener('click', function () {
    var f = document.getElementById('add');
    f.hidden = !f.hidden;
    if (!f.hidden) { document.getElementById('port').focus(); }
  });

  document.getElementById('add').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('');
    withCode(document.getElementById('code').value.trim(), function () {
      return J.post('/api/v1/firewall/rules', {
        proto: protoPick.value(), port: parseInt(document.getElementById('port').value, 10) || 0,
        source: document.getElementById('source').value.trim(), label: document.getElementById('label').value.trim()
      });
    }).then(function (x) {
      if (x.status !== 200) { throw new Error(x.data.error || 'Could not add the rule.'); }
      document.getElementById('add').reset(); protoPick.reset();
      document.getElementById('add').hidden = true;
      go.disabled = false;
      return load();
    }).catch(function (err) { say(err.message, true); go.disabled = false; });
  });

  load();
})();
