(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  var steps = document.getElementById('steps');
  var latest = null;

  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  function send(path, body) { return J.post(path, body); }
  function reauth() {
    return J.post('/api/v1/auth/reauth', { code: document.getElementById('ucode').value.trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }
  function poll(id, done) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (!j || j.error) { done('Lost track of the task. Reload in a few seconds.'); return; }
      if (j.state === 'running') { setTimeout(function () { poll(id, done); }, 1500); return; }
      done(j.state === 'ok' ? '' : (j.error || 'It failed.'));
    });
  }

  [['Verified', 'The download is checked against the checksums published with the release before anything changes.'],
   ['Test-started', 'The new program is started once in a sandbox. If it does not run, nothing is replaced.'],
   ['Reversible', 'The old program is kept. Roll back here, or on the server with: sudo josjis rollback.'],
   ['Database copy', 'A copy of the panel database is taken first, so a rollback also works after a schema change. Changes made after the update are not kept when you roll back.'],
   ['Brief restart', 'The panel and agent restart a few seconds after installing. Sites keep running.']].forEach(function (s) {
    var r = J.el('div', 'dbrow');
    r.appendChild(J.el('span', 'ur0wsim', s[0]));
    r.appendChild(J.el('span', 'u1j0d5d8', s[1]));
    steps.appendChild(r);
  });

  function show(st) {
    document.getElementById('cur').textContent = 'v' + st.current;
    document.getElementById('latest').textContent = st.newer ? 'v' + st.latest + ' is available.' : 'You are on the latest version (v' + st.latest + ').';
    latest = st.newer ? 'v' + st.latest : null;
    var inst = document.getElementById('install');
    inst.hidden = !latest;
    inst.textContent = latest ? 'Install ' + latest : 'Install update';
    document.getElementById('rollback').hidden = !st.can_rollback;
  }

  function check() {
    say('Checking…');
    return J.get('/api/v1/update').then(function (j) {
      if (!j) { return; }
      if (j.error) { say('Could not check for updates right now.', true); return; }
      say('');
      show(j);
    });
  }

  function run(path, body, label) {
    say('');
    reauth().then(function () { return send(path, body); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
      say(label + ' The panel restarts in a few seconds; reload this page afterwards.');
      poll(r.data.job, function (err) { if (err) { say(err, true); } });
    }).catch(function (e) { say(e.message, true); });
  }

  document.getElementById('check').addEventListener('click', check);
  document.getElementById('install').addEventListener('click', function () {
    if (latest && window.confirm('Install ' + latest + '? The panel restarts briefly.')) { run('/api/v1/update/apply', { version: latest }, 'Installing…'); }
  });
  document.getElementById('rollback').addEventListener('click', function () {
    if (window.confirm('Go back to the previous version? Changes made since the update are not kept.')) { run('/api/v1/update/rollback', {}, 'Rolling back…'); }
  });
  J.get('/api/v1/settings').then(function (j) { if (j && j.version) { document.getElementById('cur').textContent = 'v' + j.version; } });
})();
