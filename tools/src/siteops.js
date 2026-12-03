// What can be done to one website. Used by its overview page.
window.JJSite = (function () {
  'use strict';
  var J = window.JJ;

  function names(s) { return [s.domain].concat(s.aliases || [], s.redirects || []); }

  // HTTPS from Let's Encrypt for the domain and every alias and redirect name,
  // proved over HTTP, or a wildcard certificate proved through Cloudflare DNS.
  function enableTLS(s, done) {
    J.modal('Turn on HTTPS', function (body, close) {
      var how = J.el('p', 'jj-dtext');
      body.appendChild(how);
      var method = 'http';
      var pick = J.el('div', 'jj-tlsmethod'); pick.setAttribute('role', 'radiogroup');
      [['http', 'HTTP validation (names must point at this server, port 80 open)'], ['dns-cloudflare', 'Wildcard through Cloudflare DNS (*.' + s.domain + ')']].forEach(function (o) {
        var l = J.el('label', 'jj-wpcheck'); var i = document.createElement('input'); i.type = 'radio'; i.name = 'jj-tlsm'; i.value = o[0]; i.checked = o[0] === method;
        i.addEventListener('change', function () { if (i.checked) { method = o[0]; explain(); } });
        l.appendChild(i); l.appendChild(J.el('span', '', o[1])); pick.appendChild(l);
      });
      body.appendChild(pick);
      function explain() {
        how.textContent = method === 'http'
          ? 'A free certificate from Let\u2019s Encrypt for ' + names(s).join(', ') + '. Every one of these names must already point at this server, with port 80 open.'
          : 'A free Let\u2019s Encrypt certificate for ' + s.domain + ' and *.' + s.domain + ' (and any other name of the site), proved with a DNS record that certbot makes in Cloudflare. Needs the Certbot DNS for Cloudflare component and a token saved on the Certificates page.';
      }
      explain();
      var email = J.el('input', 'field'); email.type = 'email'; email.placeholder = 'you@example.com'; email.autocomplete = 'email';
      var r = J.el('div', 'jj-frow'); r.appendChild(J.el('label', 'jj-flabel', 'Contact email (expiry notices go here)')); r.appendChild(email); body.appendChild(r);
      var agree = J.el('label', 'jj-wpcheck'); var ai = document.createElement('input'); ai.type = 'checkbox';
      agree.appendChild(ai);
      var sp = J.el('span', '', 'I accept the ');
      var link = J.el('a', '', 'Let\u2019s Encrypt Subscriber Agreement'); link.href = 'https://letsencrypt.org/repository/'; link.target = '_blank'; link.rel = 'noopener noreferrer';
      sp.appendChild(link); agree.appendChild(sp); body.appendChild(agree);
      var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Get the certificate'); go.type = 'button';
      go.addEventListener('click', function () {
        if (!email.value.trim()) { msg.textContent = 'Type a contact email.'; return; }
        if (!ai.checked) { msg.textContent = 'Accept the agreement to continue.'; return; }
        go.disabled = true; msg.textContent = 'Getting the certificate…';
        J.confirm2FA().then(function () {
          return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/tls', { email: email.value.trim(), agree: true, method: method }); });
        }).then(function (x) {
          if (x.status !== 202) { throw new Error(x.data.error || 'Could not start.'); }
          return pollJob(x.data.job);
        }).then(function () { close(); J.toast('HTTPS is on for ' + s.domain + '. Renewal is automatic.'); if (done) { done(); } })
          .catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  // Alias names serve the same site; redirect names send visitors to the main domain.
  function editHosts(s, done, needsCert) {
    J.modal('Domain names', function (body, close) {
      body.appendChild(J.el('p', 'jj-dtext', 'Other names for ' + s.domain + '. Subdomains are websites of their own: add them with Add website.'));
      function area(label, hint, value) {
        var t = J.el('textarea', 'field jj-textarea'); t.rows = 3; t.spellcheck = false; t.autocapitalize = 'none'; t.value = (value || []).join('\n');
        var r = J.el('div', 'jj-frow'); r.appendChild(J.el('label', 'jj-flabel', label)); r.appendChild(t); r.appendChild(J.el('div', 'jj-fhint', hint)); body.appendChild(r);
        return t;
      }
      var al = area('Also serve this site', 'One name per line, for example shop.example.com. They show the same site.', s.aliases);
      var re = area('Redirect to ' + s.domain, 'One name per line, for example www.example.com. Visitors are sent to ' + s.domain + ' with a permanent redirect.', s.redirects);
      body.appendChild(J.el('p', 'jj-fhint', 'Each name must point at this server. At most 10 names in all.'));
      var msg = J.el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = J.el('button', 'fm-btn fm-primary jj-addgo', 'Save'); go.type = 'button';
      function lines(t) { return t.value.split(/[\s,]+/).map(function (x) { return x.trim().toLowerCase(); }).filter(Boolean); }
      go.addEventListener('click', function () {
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/hosts', { aliases: lines(al), redirects: lines(re) }); });
        }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not save.'); }
          close();
          var need = x.data.needs_certificate || [];
          J.toast(need.length ? 'Saved. ' + need.join(', ') + ' will redirect to ' + s.domain + ' until the certificate is renewed.' : 'The names are saved.');
          if (done) { done(); }
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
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
    J.ask({
      title: 'Remove ' + s.domain + '?',
      text: 'The site stops answering on this server and its web server settings and certificate are removed. Its files, system user and logs are kept unless you tick the box below. Its backups and databases are never deleted here.',
      details: ['Ticked, these are deleted too: the site’s folder (code, uploads, releases, environment file), the copies set aside for it after a restore or a push, its system user and group, its web server logs and its page cache.'],
      check: 'Also delete the site’s files, its system user and its logs (cannot be undone)',
      confirm: 'Remove site', danger: true, type: s.domain
    }).then(function (ok) {
      if (ok) { remove(s, !!ok.checked); }
    });
  }

  // What the removal sends: a body only when the files are to be deleted too.
  function removeRequest(deleteFiles) {
    var o = { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' } };
    if (deleteFiles) {
      o.headers['Content-Type'] = 'application/json';
      o.body = JSON.stringify({ delete_files: true });
    }
    return o;
  }

  // The parts of the site's files that were kept, and why ("folder: kept: ...").
  function keptParts(files) {
    var names = { folder: 'folder', set_aside: 'set-aside copies', user: 'system user', logs: 'logs', page_cache: 'page cache' };
    return Object.keys(files || {}).filter(function (k) { return String(files[k]).indexOf('kept') === 0; }).map(function (k) {
      return (names[k] || k) + ': ' + String(files[k]).replace(/^kept: /, '');
    });
  }

  function remove(s, deleteFiles) {
    J.withCode(function () {
      return fetch('/api/v1/sites/' + encodeURIComponent(s.domain), removeRequest(deleteFiles))
        .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    }).then(function (r) {
      if (r.status !== 200) { J.toast(r.data.error || 'Could not remove the website.', true); return; }
      if (deleteFiles) {
        var left = keptParts(r.data.files);
        J.toast(left.length ? 'The site was removed. Not deleted: ' + left.join('; ') + '.' : 'The site and its files were deleted.', left.length > 0);
      }
      J.go('/sites');
    }).catch(function (e) { if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  function restartApp(s) {
    J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(s.domain) + '/app/restart'); }).then(function (r) {
      J.toast(r.status === 200 ? 'Restarted.' : (r.data.error || 'Could not restart.'), r.status !== 200);
    }).catch(function (e) { if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  return { editHosts: editHosts, enableTLS: enableTLS, installWordPress: installWordPress, restartApp: restartApp, confirmRemove: confirmRemove, keptParts: keptParts };
})();
