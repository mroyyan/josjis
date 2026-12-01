(function () {
  'use strict';
  var J = window.JJ;
  var form = document.getElementById('add');
  var msg = document.getElementById('msg');
  var go = document.getElementById('go');
  var kind = 'static';
  var runtimePick = J.select(document.getElementById('runtime'), {
    options: [{ value: 'go', label: 'Go (runs the file named app)' }, { value: 'node', label: 'Node.js' }],
    value: 'go', label: 'Runtime'
  });
  // Load balancing: more than one server behind one address.
  var kinds = document.getElementById('kinds');
  var proxyBtn = kinds.querySelector('[data-kind="proxy"]');
  var balBtn = proxyBtn.cloneNode(true);
  balBtn.setAttribute('data-kind', 'balance');
  balBtn.textContent = 'Balance servers';
  kinds.appendChild(balBtn);
  var portRow = document.getElementById('port-row');
  var upRow = portRow.cloneNode(true);
  upRow.id = 'up-row'; upRow.hidden = true;
  upRow.querySelector('label').textContent = 'Servers, one address:port per line (2 to 8), for example 10.0.0.2:3000';
  var upInput = document.createElement('textarea');
  upInput.className = 'f'; upInput.id = 'upstreams'; upInput.rows = 3; upInput.spellcheck = false; upInput.placeholder = '10.0.0.2:3000\n10.0.0.3:3000 2   (a number after the address is its share)';
  upRow.replaceChild(upInput, upRow.querySelector('input'));
  portRow.parentNode.insertBefore(upRow, portRow.nextSibling);
  var lbRow = portRow.cloneNode(true);
  lbRow.id = 'lb-row'; lbRow.hidden = true;
  lbRow.querySelector('label').textContent = 'How to share traffic';
  var lbHost = document.createElement('div');
  lbHost.className = 'scopes'; lbHost.id = 'lb';
  lbRow.replaceChild(lbHost, lbRow.querySelector('input'));
  upRow.parentNode.insertBefore(lbRow, upRow.nextSibling);
  var lbPick = J.select(lbHost, {
    options: [{ value: 'round_robin', label: 'Round robin (take turns)' }, { value: 'least_conn', label: 'Least busy' }, { value: 'failover', label: 'Failover (first server, others only if it is down)' }],
    value: 'round_robin', label: 'Balancing'
  });
  function refreshRows() {
    upRow.hidden = kind !== 'balance'; lbRow.hidden = kind !== 'balance';
    document.getElementById('port-row').hidden = !(kind === 'proxy' || kind === 'app');
    document.getElementById('runtime-row').hidden = kind !== 'app';
    document.getElementById('entry-row').hidden = !(kind === 'app' && runtimePick.value() === 'node');
  }
  document.getElementById('runtime').addEventListener('change', refreshRows);
  var buttons = Array.prototype.slice.call(document.querySelectorAll('[data-kind]'));

  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }

  buttons.forEach(function (b) {
    b.addEventListener('click', function () {
      kind = b.getAttribute('data-kind');
      buttons.forEach(function (x) { x.className = x === b ? 'u13axn9l' : 'u1qg1q6p'; });
      refreshRows();
    });
  });

  function send() {
    var body = { domain: document.getElementById('d1').value.trim().toLowerCase(), kind: kind, port: 0 };
    if (kind === 'balance') {
      // One server per line, optionally followed by its share: "10.0.0.2:3000 3".
      var lines = upInput.value.split('\n').map(function (x) { return x.trim(); }).filter(Boolean);
      var weights = [], any = false;
      body.upstreams = lines.map(function (x) {
        var f = x.split(/\s+/), w = f.length > 1 ? parseInt(f[1], 10) : 1;
        if (f.length > 1) { any = true; }
        weights.push(w);
        return f[0];
      });
      if (any) { body.weights = weights; }
      body.lb = lbPick.value();
    }
    if (kind === 'proxy' || kind === 'app') { body.port = parseInt(document.getElementById('port').value, 10) || 0; }
    if (kind === 'app') {
      body.runtime = runtimePick.value();
      body.entry = runtimePick.value() === 'node' ? document.getElementById('entry').value.trim() : '';
    }
    return J.post('/api/v1/sites', body);
  }

  form.addEventListener('submit', function (e) {
    e.preventDefault();
    go.disabled = true;
    say('');
    var code = document.getElementById('code').value.trim();
    var step = code ? J.post('/api/v1/auth/reauth', { code: code }) : Promise.resolve({ status: 200 });
    step.then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
      return send();
    }).then(function (r) {
      if (r.status === 403 && r.data.code === 'reauth_required') {
        document.getElementById('reauth').hidden = false;
        document.getElementById('code').focus();
        throw new Error('Enter the current code from your authenticator app, then press Add website again.');
      }
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the website.'); }
      window.location.assign('/sites');
    }).catch(function (err) {
      say(err.message, true);
      go.disabled = false;
    });
  });
})();
