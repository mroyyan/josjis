// One-click apps for an empty PHP site (Joomla): the same four fields as the
// WordPress setup, an install that runs as a background job, and the login.
window.JJApps = (function () {
  'use strict';
  var J = window.JJ;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var APPS = {
    joomla: { name: 'Joomla', version: '6.2.2', php: '8.3', login: '/administrator/' },
    nextcloud: { name: 'Nextcloud', version: '35.0.3', php: '8.3', login: '/index.php/login',
      extra: 'Its files are kept in nextcloud-data beside the public folder, never where the web server can reach them, and the site switches to the Nextcloud web server preset (WebDAV, CalDAV and CardDAV). Needs about 512 MB of memory free for it. Raise the upload limit on the Performance tab for large files.' }
  };

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(j.result); } else { reject(new Error((j && j.error) || 'The installation did not finish.')); }
        });
      })();
    });
  }

  function install(s, id, done) {
    var a = APPS[id];
    if (!a) { return; }
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-addsite';
    var form = el('form');
    form.noValidate = true;
    form.appendChild(el('h2', 'd jj-dtitle', 'Install ' + a.name));
    form.appendChild(el('p', 'jj-dtext', 'Downloads ' + a.name + ' ' + a.version + ' from its official release and checks it against the checksum built into Josjis, creates its database, and runs its installer with the admin account below before the site goes live, so nobody else can claim it. The site must be empty and run PHP ' + a.php + ' or newer.'));
    if (a.extra) { form.appendChild(el('p', 'jj-dtext', a.extra)); }
    var f = window.JJWP.fields(form);
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert');
    var go = el('button', 'fm-btn fm-primary jj-addgo', 'Install ' + a.name); go.type = 'submit';
    form.appendChild(msg); form.appendChild(go);
    var x = el('button', 'jj-dclose'); x.type = 'button'; x.setAttribute('aria-label', 'Close');
    x.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    x.addEventListener('click', function () { dlg.close(); });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var problem = f.check();
      if (problem) { msg.textContent = problem; return; }
      var v = f.values();
      var body = { app: id, title: v.title, admin_user: v.admin_user, admin_password: v.admin_password, admin_email: v.admin_email };
      go.disabled = true; msg.textContent = ''; go.textContent = 'Installing ' + a.name + '…';
      J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/apps', body); }).then(function (r) {
        if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the installation.'); }
        return pollJob(r.data.job);
      }).then(function () {
        dlg.removeChild(form);
        var w = el('div');
        w.appendChild(el('h2', 'd jj-dtitle', a.name + ' is ready.'));
        w.appendChild(el('p', 'jj-dtext', 'Sign in at https://' + s.domain + a.login + ' as ' + v.admin_user + '. Copy the password now: it is not shown again.'));
        var pw = el('pre', 'jj-logbox', v.admin_password);
        w.appendChild(pw);
        var ok = el('button', 'fm-btn fm-primary jj-addgo', 'Done'); ok.type = 'button';
        ok.addEventListener('click', function () { dlg.close(); });
        w.appendChild(ok);
        dlg.appendChild(w);
        dlg.addEventListener('close', function () { if (done) { done(); } });
      }).catch(function (err) {
        if (err.message !== 'Cancelled.') { msg.textContent = err.message; }
        go.disabled = false; go.textContent = 'Install ' + a.name;
      });
    });
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    dlg.appendChild(x); dlg.appendChild(form);
    document.body.appendChild(dlg);
    dlg.showModal();
  }

  return { install: install, apps: APPS };
})();
