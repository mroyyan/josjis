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
  function refreshRows() {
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
