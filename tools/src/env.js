(function () {
  'use strict';
  var J = window.JJ;
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/env$/) || [])[1] || '');
  var box = document.getElementById('vars');
  var msg = document.getElementById('msg');
  document.getElementById('site').textContent = site;
  document.getElementById('deploy-link').href = '/sites/' + encodeURIComponent(site) + '/deployments';
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/env';

  function request(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (r) { return r.json().catch(function () { return {}; }).then(function (d) { return { status: r.status, data: d }; }); });
  }

  // Run fn after a second factor code, which is asked for with a prompt.
  function withCode(_c, fn) { return J.withCode(fn); }
  function ask() { return 'ok'; }

  function row(v) {
    var r = J.el('div', 'u142hgjw');
    r.appendChild(J.el('span', 'm u1isdjf8', v.name));
    var val = J.el('span', 'm u1x0mfwp', '••••••••');
    r.appendChild(val);
    r.appendChild(J.el('span', 'u3pcr7k', J.when(v.updated)));
    var act = J.el('span', 'uywjp62');
    var rev = J.el('button', 'u1i7d7fb', 'Reveal');
    rev.type = 'button';
    rev.addEventListener('click', function () {
      var c = ask('Enter your authenticator code to reveal ' + v.name + ':');
      if (!c) { return; }
      withCode(c, function () { return J.post(base + '/' + encodeURIComponent(v.name) + '/reveal'); }).then(function (r2) {
        if (r2.status !== 200) { throw new Error(r2.data.error || 'Could not reveal the value.'); }
        val.textContent = r2.data.value;
        setTimeout(function () { val.textContent = '••••••••'; }, 15000);
      }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
    });
    var del = J.el('button', 'u1rx2uyq', 'Delete');
    del.type = 'button';
    del.addEventListener('click', function () {
      J.ask({ title: 'Delete ' + v.name + '?', text: 'The variable is removed from this site’s environment. The site may stop working if it needs it.', confirm: 'Delete variable', danger: true }).then(function (ok) {
        if (!ok) { return; }
        var c = ask('Enter your authenticator code:');
        if (!c) { return; }
        withCode(c, function () { return request('DELETE', base + '/' + encodeURIComponent(v.name)); }).then(function (r2) {
          if (r2.status !== 200) { throw new Error(r2.data.error || 'Could not delete.'); }
          load();
        }).catch(function (e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
    });
    act.appendChild(del); act.appendChild(rev);
    r.appendChild(act);
    return r;
  }

  function load() {
    return J.get(base).then(function (j) {
      if (!j) { return; }
      box.textContent = '';
      if (j.error) { box.appendChild(J.el('div', 'u1qazhe3 empty', j.error === 403 ? 'Only administrators can manage variables.' : 'Could not load variables.')); return; }
      document.getElementById('count').textContent = j.vars.length + (j.vars.length === 1 ? ' variable' : ' variables');
      if (!j.vars.length) { box.appendChild(J.el('div', 'u1qazhe3 empty', 'No variables yet.')); }
      j.vars.forEach(function (v) { box.appendChild(row(v)); });
    });
  }

  document.getElementById('add').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('');
    var name = document.getElementById('vname').value.trim();
    withCode(document.getElementById('code').value.trim(), function () {
      return request('PUT', base + '/' + encodeURIComponent(name), { value: document.getElementById('vvalue').value });
    }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not save the variable.'); }
      document.getElementById('add').reset();
      say(r.data.applied ? 'Saved and written to the site.' : 'Saved. It will be written to the site on the next deploy.');
      go.disabled = false;
      return load();
    }).catch(function (err) { say(err.message, true); go.disabled = false; });
  });

  load();
})();
