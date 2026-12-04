// One-click apps for an empty PHP site (Joomla, Nextcloud) or a reverse-proxy
// site (n8n): the same four fields as the
// WordPress setup, an install that runs as a background job, and the login.
window.JJApps = (function () {
  'use strict';
  var J = window.JJ;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var APPS = {
    joomla: { name: 'Joomla', version: '6.2.2', php: '8.3', login: '/administrator/' },
    nextcloud: { name: 'Nextcloud', version: '35.0.3', php: '8.3', login: '/index.php/login',
      extra: 'Its files are kept in nextcloud-data beside the public folder, never where the web server can reach them, and the site switches to the Nextcloud web server preset (WebDAV, CalDAV and CardDAV). Needs about 512 MB of memory free for it. Raise the upload limit on the Performance tab for large files.' },
    n8n: { name: 'n8n', version: '3.4.3', login: '/signin', noTitle: true, byEmail: true,
      intro: 'Runs the official n8n 3.4.3 Docker image, pinned by its digest (Docker refuses any other content), behind this reverse-proxy site on 127.0.0.1 at its port only. Its data (SQLite) is in a Docker volume of its own, its encryption key is made and kept by the server, and the owner account below is set before it starts, so nobody else can claim it. Needs Docker from Components and about 640 MB of free memory.',
      extra: 'You sign in with the email address. While n8n is managed this way, the owner\'s name, email and password are set from here and cannot be changed in n8n itself. Anyone with an n8n account can run code inside its container: invite only people you trust.' }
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

  function info(id) {
    var a = APPS[id];
    if (!a) { return null; }
    return {
      name: a.name, noTitle: !!a.noTitle, extra: a.extra || '',
      intro: a.intro || 'Downloads ' + a.name + ' ' + a.version + ' from its official release and checks it against the checksum built into Josjis, creates its database, and runs its installer with the admin account below before the site goes live, so nobody else can claim it. The site must be empty and run PHP ' + a.php + ' or newer.'
    };
  }

  // Starts the installation in an existing site and waits for it.
  function run(domain, id, v) {
    var body = { app: id, title: v.title, admin_user: v.admin_user, admin_password: v.admin_password, admin_email: v.admin_email };
    return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(domain) + '/apps', body); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the installation.'); }
      return pollJob(r.data.job);
    });
  }

  // The "it is ready" view with the sign-in details.
  function ready(s, id, v, done) {
    var a = APPS[id];
    var w = el('div');
    w.appendChild(el('h2', 'd jj-dtitle', a.name + ' is ready.'));
    w.appendChild(el('p', 'jj-dtext', 'Sign in at https://' + s.domain + a.login + ' as ' + (a.byEmail ? v.admin_email : v.admin_user) + '. Copy the password now: it is not shown again.'));
    w.appendChild(el('pre', 'jj-logbox', v.admin_password));
    var ok = el('button', 'fm-btn fm-primary jj-addgo', 'Done'); ok.type = 'button';
    ok.addEventListener('click', done);
    w.appendChild(ok);
    return w;
  }

  function install(s, id, done) {
    var a = APPS[id];
    if (!a) { return; }
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-addsite';
    var form = el('form');
    form.noValidate = true;
    form.appendChild(el('h2', 'd jj-dtitle', 'Install ' + a.name));
    form.appendChild(el('p', 'jj-dtext', info(id).intro));
    if (a.extra) { form.appendChild(el('p', 'jj-dtext', a.extra)); }
    var f = window.JJWP.fields(form);
    if (a.noTitle) { f.rows[0].querySelector('input').value = a.name; f.rows[0].hidden = true; }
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
      go.disabled = true; msg.textContent = ''; go.textContent = 'Installing ' + a.name + '…';
      run(s.domain, id, v).then(function () {
        dlg.removeChild(form);
        dlg.appendChild(ready(s, id, v, function () { dlg.close(); }));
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

  return { install: install, apps: APPS, info: info, run: run, ready: ready };
})();
