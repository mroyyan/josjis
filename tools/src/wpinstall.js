// WordPress setup shared by "Add website" and a PHP site's page: the fields
// for the site title and the admin account, the install itself, and the
// "it is ready" view with the login details.
window.JJWP = (function () {
  'use strict';
  var J = window.JJ;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function row(label, node, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    return r;
  }
  function field(ph, value) {
    var i = el('input', 'field');
    i.placeholder = ph || ''; i.autocomplete = 'off'; i.spellcheck = false; i.autocapitalize = 'none';
    if (value) { i.value = value; }
    return i;
  }
  function randomPassword() {
    var abc = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789';
    var a = new Uint8Array(20); crypto.getRandomValues(a);
    return Array.prototype.map.call(a, function (x) { return abc[x % abc.length]; }).join('');
  }

  // The four fields, added to a form. rows can be shown or hidden together.
  function fields(form) {
    var title = field('My site');
    var user = field('webmaster', 'webmaster');
    var email = field('you@example.com');
    email.type = 'email';
    var pass = field('', randomPassword());
    pass.className += ' jj-mono';
    var rows = [
      row('Site title', title),
      row('Admin user name', user),
      row('Admin email address', email),
      row('Admin password', pass, 'Made for you. Copy it now: it is not shown again after this window.')
    ];
    rows.forEach(function (r) { form.appendChild(r); });
    return {
      rows: rows,
      show: function (on) { rows.forEach(function (r) { r.hidden = !on; }); },
      values: function () { return { title: title.value.trim(), admin_user: user.value.trim(), admin_email: email.value.trim(), admin_password: pass.value }; },
      check: function () {
        var v = this.values();
        if (!v.title) { title.focus(); return 'Give the site a title.'; }
        if (!/^[a-z][a-z0-9_]{2,31}$/.test(v.admin_user)) { user.focus(); return 'The admin user name is 3 to 32 lower case letters, digits or underscores, starting with a letter.'; }
        if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v.admin_email)) { email.focus(); return 'Type a valid admin email address.'; }
        if (v.admin_password.length < 12) { pass.focus(); return 'The admin password needs at least 12 characters.'; }
        return '';
      }
    };
  }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(j.result); } else { reject(new Error((j && j.error) || 'The installation did not finish.')); }
        });
      })();
    });
  }

  // Installs and sets up WordPress in an existing PHP site.
  function install(domain, vals) {
    return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(domain) + '/wordpress', vals); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the installation.'); }
      return pollJob(r.data.job);
    });
  }

  function removeSite(domain) {
    return fetch('/api/v1/sites/' + encodeURIComponent(domain), {
      method: 'DELETE', credentials: 'same-origin',
      headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }
    }).catch(function () {});
  }

  function copyRow(label, value, secret) {
    var r = el('div', 'jj-vrow');
    r.appendChild(el('span', 'jj-vlabel', label));
    r.appendChild(el('span', 'jj-vvalue' + (secret ? ' secret' : ''), value));
    var c = el('button', 'fm-btn fm-small jj-vcopy', 'Copy');
    c.type = 'button';
    c.addEventListener('click', function () {
      var done = function () { c.textContent = 'Copied'; setTimeout(function () { c.textContent = 'Copy'; }, 1500); };
      if (navigator.clipboard && navigator.clipboard.writeText) { navigator.clipboard.writeText(value).then(done, function () {}); }
    });
    r.appendChild(c);
    return r;
  }

  // The view shown when WordPress is ready.
  function ready(domain, vals, manage) {
    var w = el('div');
    w.appendChild(el('h2', 'd jj-dtitle', 'WordPress is ready.'));
    w.appendChild(el('p', 'jj-dtext', 'The database and the admin account are set up. Copy the password now: it is not shown again.'));
    w.appendChild(copyRow('Login', 'https://' + domain + '/wp-admin/'));
    w.appendChild(copyRow('User', vals.admin_user));
    w.appendChild(copyRow('Password', vals.admin_password, true));
    var go = el('button', 'fm-btn fm-primary jj-addgo', 'Manage ' + domain);
    go.type = 'button';
    go.addEventListener('click', manage);
    w.appendChild(go);
    return w;
  }

  return { fields: fields, install: install, removeSite: removeSite, ready: ready };
})();
