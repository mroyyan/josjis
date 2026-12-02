// Updates: the version that runs, whether there is a newer one, and how an update stays safe.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('st');
  if (!box) { return; }
  var STEPS = [
    ['Verified', 'The download is checked against the checksums published with the release before anything changes.'],
    ['Test-started', 'The new program is started once in a sandbox. If it does not run, nothing is replaced.'],
    ['Reversible', 'The old program is kept. Roll back here, or on the server with: sudo josjis rollback.'],
    ['Database copy', 'A copy of the panel database is taken first, so a rollback also works after a schema change. Changes made after the update are not kept when you roll back.'],
    ['Brief restart', 'The panel and agent restart a few seconds after installing. Sites keep running.']
  ];
  var latest = null, canRollback = false, busy = '';
  var curTile = null, actTile = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  function poll(id, done) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (!j || j.error) { done('Lost track of the task. Reload in a few seconds.'); return; }
      if (j.state === 'running') { setTimeout(function () { poll(id, done); }, 1500); return; }
      done(j.state === 'ok' ? '' : (j.error || 'It failed.'));
    });
  }

  function draw(st) {
    if (st) { latest = st.newer ? 'v' + st.latest : null; canRollback = !!st.can_rollback; draw.state = st; }
    st = draw.state;
    curTile.querySelector('.jj-tn').textContent = st ? 'v' + st.current : '–';
    actTile.textContent = '';
    var label = !st ? 'Not checked yet' : st.newer ? 'v' + st.latest + ' is out' : 'Up to date';
    actTile.appendChild(el('div', 'jj-tl', 'Update'));
    var big = el('div', 'd jj-tn jj-tnsmall', label);
    actTile.appendChild(big);
    actTile.appendChild(el('div', 'jj-ts', busy || (!st ? 'Check to see whether a newer version is out.' : st.newer ? 'Installing restarts the panel briefly.' : 'You are on the latest version (v' + st.latest + ').')));
    var btns = el('div', 'jj-tilebtns');
    var check = el('button', 'jj-tilebtn', 'Check for updates');
    check.type = 'button'; check.disabled = !!busy; check.addEventListener('click', checkNow);
    btns.appendChild(check);
    if (latest) {
      var inst = el('button', 'jj-tilebtn', 'Install ' + latest);
      inst.type = 'button'; inst.disabled = !!busy;
      inst.addEventListener('click', function () { confirmRun('Install ' + latest + '?', 'The panel restarts briefly.', 'Install', '/api/v1/update/apply', { version: latest }, 'Installing…'); });
      btns.appendChild(inst);
    }
    if (canRollback) {
      var rb = el('button', 'jj-tilebtn alt', 'Roll back');
      rb.type = 'button'; rb.disabled = !!busy;
      rb.addEventListener('click', function () { confirmRun('Go back to the previous version?', 'Changes made since the update are not kept.', 'Roll back', '/api/v1/update/rollback', {}, 'Rolling back…'); });
      btns.appendChild(rb);
    }
    actTile.appendChild(btns);
  }

  function checkNow() {
    busy = 'Checking…'; draw();
    J.get('/api/v1/update').then(function (j) {
      busy = '';
      if (!j) { draw(); return; }
      if (j.error) { draw(); J.toast('Could not check for updates right now.', true); return; }
      draw(j);
    });
  }

  function confirmRun(title, text, label, path, body, working) {
    J.modal(title, function (b, close) {
      b.appendChild(el('p', 'jj-dtext', text));
      var go = el('button', 'fm-btn fm-primary jj-addgo', label);
      go.type = 'button';
      go.addEventListener('click', function () {
        close();
        J.confirm2FA().then(function () { return J.post(path, body); }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
          busy = working + ' The panel restarts in a few seconds; reload this page afterwards.'; draw();
          poll(r.data.job, function (err) { busy = ''; draw(); if (err) { J.toast(err, true); } });
        }).catch(function (e) { busy = ''; draw(); fail(e); });
      });
      b.appendChild(go);
    });
  }

  var bento = el('div', 'jj-bento jj-bento-rev');
  var side = el('div', 'jj-bento-side jj-fwside');
  curTile = J.tile('lime', 'Installed version', '–', 'The program running now.');
  curTile.querySelector('.jj-tn').classList.add('jj-tnsmall');
  actTile = el('section', 'jj-tile jj-t-dark');
  side.appendChild(curTile); side.appendChild(actTile);
  var main = el('div', 'jj-bento-main');
  var c = J.card('How updates stay safe');
  STEPS.forEach(function (s) {
    var r = el('div', 'jj-act');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', s[0]));
    t.appendChild(el('div', 'jj-act-sub', s[1]));
    r.appendChild(t);
    c.appendChild(r);
  });
  main.appendChild(c);
  bento.appendChild(side); bento.appendChild(main);
  box.appendChild(bento);
  draw();
  J.get('/api/v1/settings').then(function (j) { if (j && j.version && !draw.state) { curTile.querySelector('.jj-tn').textContent = 'v' + j.version; } });
})();
