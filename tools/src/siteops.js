// What can be done to one website. Used by its overview page.
window.JJSite = (function () {
  'use strict';
  var J = window.JJ;

  function enableTLS(s, done) {
    var email = window.prompt('Contact email for Let\'s Encrypt (expiry notices are sent here):');
    if (!email) { return; }
    if (!window.confirm('Get a free certificate for ' + s.domain + ' from Let\'s Encrypt?\n\nBy continuing you accept the Let\'s Encrypt Subscriber Agreement (https://letsencrypt.org/repository/). The domain must already point at this server, with port 80 open.')) { return; }
    J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/tls', { email: email.trim(), agree: true }); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
      return pollJob(r.data.job);
    }).then(function () { window.alert('HTTPS is on for ' + s.domain + '. Renewal is automatic.'); if (done) { done(); } })
      .catch(function (e) { window.alert(e.message); });
  }

  function installWordPress(s, done) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-addsite';
    var form = J.el('form');
    form.noValidate = true;
    form.appendChild(J.el('h2', 'd jj-dtitle', 'Install WordPress'));
    form.appendChild(J.el('p', 'jj-dtext', 'Downloads WordPress from wordpress.org and checks it, creates its database, and sets up the admin account below, so nobody else can claim the site.'));
    var wp = window.JJWP.fields(form);
    var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert');
    var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Install WordPress');
    go.type = 'submit';
    form.appendChild(msg); form.appendChild(go);
    var x = J.el('button', 'jj-dclose');
    x.type = 'button'; x.setAttribute('aria-label', 'Close');
    x.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    x.addEventListener('click', function () { dlg.close(); });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var problem = wp.check();
      if (problem) { msg.textContent = problem; return; }
      var vals = wp.values();
      go.disabled = true; msg.textContent = ''; go.textContent = 'Installing WordPress…';
      window.JJWP.install(s.domain, vals).then(function () {
        dlg.removeChild(form);
        dlg.appendChild(window.JJWP.ready(s.domain, vals, function () { dlg.close(); }));
        dlg.addEventListener('close', function () { if (done) { done(); } });
      }).catch(function (err) {
        if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
        go.disabled = false; go.textContent = 'Install WordPress';
      });
    });
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    dlg.appendChild(x); dlg.appendChild(form);
    document.body.appendChild(dlg);
    dlg.showModal();
  }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  function confirmRemove(s) {
    if (!window.confirm('Remove ' + s.domain + ' from the web server? Its files are kept.')) { return; }
    remove(s);
  }

  function remove(s) {
    J.withCode(function () {
      return fetch('/api/v1/sites/' + encodeURIComponent(s.domain), {
        method: 'DELETE', credentials: 'same-origin',
        headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    }).then(function (r) {
      if (r.status !== 200) { window.alert(r.data.error || 'Could not remove the website.'); return; }
      J.go('/sites');
    }).catch(function (e) { if (e.message !== 'Cancelled.') { window.alert(e.message); } });
  }

  function restartApp(s) {
    J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/app/restart'); }).then(function (r) {
      window.alert(r.status === 200 ? 'Restarted.' : (r.data.error || 'Could not restart.'));
    }).catch(function (e) { if (e.message !== 'Cancelled.') { window.alert(e.message); } });
  }

  return { enableTLS: enableTLS, installWordPress: installWordPress, restartApp: restartApp, confirmRemove: confirmRemove };
})();
