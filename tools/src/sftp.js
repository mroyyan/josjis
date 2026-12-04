// SFTP-only accounts of one PHP website: a login that signs in with an SSH key,
// lands in the site's folder and writes files as the site.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/sftp$/.exec(window.location.pathname);
  var box = document.getElementById('sftp');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/sftp';
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var info = { accounts: [], max: 10, max_keys: 5, port: 22, path: '/site/public' };

  function api(method, path, body) {
    return fetch(path, { method: method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: body ? JSON.stringify(body) : undefined })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function secured(fn) { return J.confirm2FA().then(function () { return J.withCode(fn); }); }
  function when(s) { if (!s) { return ''; } var d = new Date(s); return isNaN(d) ? '' : d.toLocaleString(); }
  function host() { return window.location.hostname; }

  // The fingerprint of a pasted key, as ssh-keygen -l shows it (SHA256:...), so
  // it can be compared with the one on the user's own computer before saving.
  function fingerprint(line) {
    var parts = line.trim().split(/\s+/);
    if (parts.length < 2 || !/^(ssh-ed25519|ecdsa-sha2-nistp(256|384|521)|ssh-rsa)$/.test(parts[0]) || !window.crypto || !window.crypto.subtle) { return Promise.resolve(''); }
    var raw;
    try { raw = window.atob(parts[1]); } catch (e) { return Promise.resolve(''); }
    var bytes = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) { bytes[i] = raw.charCodeAt(i); }
    return window.crypto.subtle.digest('SHA-256', bytes).then(function (h) {
      var s = '', b = new Uint8Array(h);
      for (var j = 0; j < b.length; j++) { s += String.fromCharCode(b[j]); }
      return 'SHA256:' + window.btoa(s).replace(/=+$/, '');
    }).catch(function () { return ''; });
  }

  function row(label, node, hint, body) {
    var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    body.appendChild(r); return r;
  }

  // One dialog both creates an account (with its first key) and adds a key to one.
  function keyForm(acc) {
    J.modal(acc ? 'Add a key to ' + acc.name : 'New SFTP account', function (body, close) {
      var name = el('input', 'field'); name.placeholder = 'designer'; name.maxLength = 24; name.autocomplete = 'off'; name.spellcheck = false;
      var login = el('div', 'jj-fhint jj-sftplogin');
      if (!acc) {
        var nameRow = row('Name', name, '2 to 24 lower-case letters, digits or dashes, starting with a letter.', body);
        nameRow.appendChild(login);
        // The system user is made from the site and the name (sf + 10 hex digits of a SHA-256), the same way the server does it.
        name.addEventListener('input', function () {
          var n = name.value.trim();
          if (!n || !window.crypto || !window.crypto.subtle) { login.textContent = ''; return; }
          window.crypto.subtle.digest('SHA-256', new TextEncoder().encode('sftp\u0000' + site + '\u0000' + n)).then(function (h) {
            var hex = Array.prototype.map.call(new Uint8Array(h), function (b) { return ('0' + b.toString(16)).slice(-2); }).join('');
            if (name.value.trim() === n) { login.textContent = 'Login name: sf' + hex.slice(0, 10); }
          }).catch(function () { login.textContent = ''; });
        });
      }
      var key = el('textarea', 'field jj-sftppaste'); key.placeholder = 'ssh-ed25519 AAAAC3Nza… you@laptop'; key.spellcheck = false; key.autocomplete = 'off';
      row('Public key', key, 'Paste one public key line (the .pub file): Ed25519, ECDSA, or RSA of 3072 bits or more, without options. There are no passwords.', body);
      var fp = el('div', 'jj-sftpfp jj-fhint'); body.appendChild(fp);
      key.addEventListener('input', function () {
        fingerprint(key.value).then(function (f) { fp.textContent = f ? 'Fingerprint: ' + f : ''; });
      });
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', acc ? 'Add key' : 'Create account'); go.type = 'button';
      go.addEventListener('click', function () {
        var payload = { name: acc ? acc.name : name.value.trim(), add: key.value.trim() };
        go.disabled = true; msg.textContent = '';
        secured(function () { return api('POST', base, payload); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not save.'); }
          close();
          var w = (r.data.warnings || []).join(' ');
          J.toast(acc ? 'The key is added.' : 'The account is ready.' + (w ? ' ' + w : ''), !!w);
          load();
        }).catch(function (err) { go.disabled = false; msg.textContent = err.message === 'Cancelled.' ? '' : err.message; });
      });
      body.appendChild(go);
    });
  }

  function removeKey(acc, k) {
    J.modal('Remove this key?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Whoever has the matching private key can no longer sign in as ' + acc.user + '. ' + k.fingerprint));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove key'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        secured(function () { return api('POST', base, { name: acc.name, remove: k.fingerprint }); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not remove the key.'); }
          close(); J.toast('The key is removed.'); load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
      body.appendChild(go);
    });
  }

  function remove(acc) {
    J.modal('Delete “' + acc.name + '”?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Its open sessions end and it can no longer sign in. The site’s files are kept.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Delete account'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        secured(function () { return api('DELETE', base + '/' + encodeURIComponent(acc.name)); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete.'); }
          close(); J.toast('Deleted.'); load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
      body.appendChild(go);
    });
  }

  function connect(acc) {
    J.modal('Connect as ' + acc.name, function (body) {
      body.appendChild(el('p', 'jj-dtext', 'Use any SFTP client (FileZilla, WinSCP, Cyberduck, sftp) with the private key that matches one of this account’s keys.'));
      var g = el('div', 'jj-sftphint');
      var cmd = 'sftp ' + (info.port !== 22 ? '-P ' + info.port + ' ' : '') + acc.user + '@' + host();
      [['Host', host()], ['Port', String(info.port || 22)], ['User', acc.user], ['Folder', info.path], ['Command', cmd]].forEach(function (x) {
        g.appendChild(el('span', 'jj-flabel', x[0]));
        g.appendChild(el('code', '', x[1]));
        var c = el('button', 'fm-btn fm-small', 'Copy'); c.type = 'button';
        c.addEventListener('click', function () { J.copy(x[1], c); });
        g.appendChild(c);
      });
      body.appendChild(g);
      body.appendChild(el('p', 'jj-fhint', 'You start in the site’s public folder; one level up is the rest of the site. Files you upload belong to the site, as if PHP had written them. Links (symlinks) cannot be made.' + (info.readonly_code ? ' This site’s code is read-only: only wp-content/uploads, cache and upgrade can change.' : '')));
    });
  }

  function accountRow(acc) {
    var r = el('div', 'jj-taskrow');
    var name = el('div', 'jj-compname2');
    name.appendChild(el('strong', '', acc.name));
    name.appendChild(el('small', '', acc.user + '@' + host()));
    var keys = el('div', 'jj-sftpkeys');
    (acc.keys || []).forEach(function (k) {
      var kr = el('div', 'jj-sftpkey');
      kr.appendChild(el('code', '', k.fingerprint));
      kr.appendChild(el('span', '', k.type.replace(/^ssh-|-sha2-nistp/g, '') + (k.bits ? ' ' + k.bits : '') + (k.comment ? ' · ' + k.comment : '')));
      if ((acc.keys || []).length > 1) {
        var x = el('button', 'fm-btn fm-small', 'Remove'); x.type = 'button';
        x.addEventListener('click', function () { removeKey(acc, k); });
        kr.appendChild(x);
      }
      keys.appendChild(kr);
    });
    name.appendChild(keys);
    r.appendChild(name);
    r.appendChild(el('span', 'jj-taskwhen', (acc.keys || []).length + ((acc.keys || []).length === 1 ? ' key' : ' keys')));
    var last = el('div', 'jj-tasklast');
    last.appendChild(el('span', 'jj-dstate jj-dstate-' + (acc.suspended ? 'off' : 'on'), acc.suspended ? 'Blocked' : 'Active'));
    if (acc.updated) { last.appendChild(el('small', '', 'changed ' + when(acc.updated))); }
    r.appendChild(last);
    var acts = el('div', 'jj-compacts');
    var conn = el('button', 'fm-btn fm-small', 'Connect'); conn.type = 'button'; conn.addEventListener('click', function () { connect(acc); });
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn'); more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + acc.name); more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      var items = [];
      if (!acc.suspended && (acc.keys || []).length < info.max_keys) { items.push({ label: 'Add key…', run: function () { keyForm(acc); } }); }
      items.push(null, { label: 'Delete…', danger: true, run: function () { remove(acc); } });
      J.menu(wrap, items);
    });
    wrap.appendChild(more);
    acts.appendChild(conn); acts.appendChild(wrap);
    r.appendChild(acts);
    return r;
  }

  function draw() {
    box.textContent = '';
    var accs = info.accounts || [];
    var head = el('section', 'jj-card jj-wphead');
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', accs.length ? accs.length + (accs.length === 1 ? ' SFTP account' : ' SFTP accounts') : 'No SFTP accounts'));
    left.appendChild(el('div', 'jj-fwsub', 'Give someone file access to this site only: an SFTP login with an SSH key, no password and no shell, locked in the site’s folder. What it uploads belongs to the site.'));
    top.appendChild(left);
    var add = el('button', 'fm-btn fm-primary', 'Add account'); add.type = 'button'; add.addEventListener('click', function () { keyForm(null); });
    add.disabled = accs.length >= info.max || info.isolated || !info.ready;
    top.appendChild(add);
    head.appendChild(top);
    if (!info.ready && info.problem) { head.appendChild(el('div', 'jj-dmsg', info.problem)); }
    if (info.isolated) { head.appendChild(el('div', 'jj-dmsg', 'The site is isolated: its SFTP accounts cannot sign in until it is brought back.')); }
    box.appendChild(head);
    var keysN = accs.reduce(function (n, a) { return n + ((a.keys || []).length); }, 0);
    var susp = accs.filter(function (a) { return a.suspended; }).length;
    box.appendChild(J.tiles([
      { key: 'acc', color: 'lime', label: 'Accounts', value: accs.length + ' / ' + (info.max || 0), sub: accs.length ? 'Each one signs in with an SSH key.' : 'Nobody has access yet.' },
      { key: 'keys', color: 'purple', label: 'SSH keys', value: keysN, sub: 'Public keys on all accounts.' },
      { key: 'susp', color: susp ? 'orange' : 'yellow', label: 'Suspended', value: susp, sub: susp ? 'They cannot sign in now.' : 'Every account can sign in.' },
      { key: 'port', color: 'dark', label: 'Server port', value: info.port || 22, sub: 'Files are under ' + (info.path || '/site/public') + '.' }
    ]));
    var card = el('section', 'jj-card jj-complist');
    if (!accs.length) { card.appendChild(el('div', 'jj-empty', 'Nobody has SFTP access to this site. Add an account with the public key of the person who needs it.')); }
    else {
      var hd = el('div', 'jj-taskrow jj-thead');
      ['Account', 'Keys', 'State', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
      card.appendChild(hd);
      var list = el('div', 'jj-complistbody');
      accs.forEach(function (a) { list.appendChild(accountRow(a)); });
      card.appendChild(list);
    }
    box.appendChild(card);
  }

  function load() {
    return J.get(base).then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only operators and administrators can see the SFTP accounts.' : 'Could not load the SFTP accounts. They are for PHP sites.')); return; }
      info = j; info.accounts = j.accounts || []; info.max = j.max || 10; info.max_keys = j.max_keys || 5; info.port = j.port || 22; info.path = j.path || '/site/public';
      draw();
    });
  }
  load();
})();
