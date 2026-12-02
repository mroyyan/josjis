// Servers: the ones this panel manages, how to add one, a floating address, and copying a site.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sv');
  if (!box) { return; }
  var data = null, vip = null, copyBusy = '';
  var tilesHost = null, listHost = null, vipHost = null, copyHost = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  function field(body, label, node, hint) {
    var r = el('div', 'jj-frow');
    r.appendChild(el('label', 'jj-flabel', label));
    r.appendChild(node);
    if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
    body.appendChild(r);
    return node;
  }
  function input(ph) { var i = el('input', 'field'); i.placeholder = ph; i.autocomplete = 'off'; i.spellcheck = false; return i; }

  // ---- Servers ---------------------------------------------------------------
  function select(name) {
    J.post('/api/v1/servers/select', { name: name }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not switch.'); }
      J.go('/');
    }).catch(fail);
  }

  function removeServer(s) {
    J.modal('Remove ' + s.name + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', s.name + ' is no longer managed from this panel. Its sites keep running.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove server');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.confirm2FA().then(function () {
          return fetch('/api/v1/servers/' + encodeURIComponent(s.name), { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' } });
        }).then(function (r) { if (!r.ok) { throw new Error('Could not remove it.'); } close(); J.toast('Removed.'); return load(); })
          .catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }

  function addServer() {
    J.modal('Add a server', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Run josjis relay-info on the other server to get its fingerprint, and authorize this panel’s fingerprint there first.'));
      var name = field(body, 'Name', input('web2')); name.maxLength = 31;
      var addr = field(body, 'Address', input('10.0.0.3:7443'));
      var fp = field(body, 'Server fingerprint', input('From josjis relay-info there'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Add server');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!name.value.trim() || !addr.value.trim() || !fp.value.trim()) { msg.textContent = 'Fill in all three.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          go.textContent = 'Connecting…';
          return J.post('/api/v1/servers', { name: name.value.trim(), addr: addr.value.trim(), fingerprint: fp.value.trim() });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not add the server.'); }
          close(); J.toast('Added. Use Manage to switch to it.'); return load();
        }).catch(function (e) { go.disabled = false; go.textContent = 'Add server'; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
      setTimeout(function () { name.focus(); }, 0);
    });
  }

  function row(name, addr, active, server) {
    var r = el('div', 'jj-svrow');
    var n = el('div', 'jj-compname2');
    n.appendChild(el('strong', '', name));
    n.appendChild(el('small', '', server ? addr : 'The one this panel runs on'));
    r.appendChild(n);
    r.appendChild(el('span', 'jj-svaddr', server ? addr : 'local'));
    var st = el('div', 'jj-compstatus');
    st.appendChild(el('span', 'jj-dstate jj-dstate-' + (active ? 'on' : 'off'), active ? 'Managing now' : 'Not selected'));
    r.appendChild(st);
    var acts = el('div', 'jj-compacts');
    if (!active) {
      var m = el('button', 'fm-btn fm-small fm-primary', 'Manage');
      m.type = 'button';
      m.addEventListener('click', function () { select(server ? name : 'local'); });
      acts.appendChild(m);
    }
    if (server) {
      var rm = el('button', 'fm-btn fm-small', 'Remove');
      rm.type = 'button';
      rm.addEventListener('click', function () { removeServer(server); });
      acts.appendChild(rm);
    }
    r.appendChild(acts);
    return r;
  }

  function drawTiles() {
    tilesHost.textContent = '';
    var fpText = data.panel_fingerprint || '';
    var fp = J.tile('lime', 'This panel’s fingerprint', null, 'Authorize it on the other server first, then add that server here.');
    fp.classList.add('jj-tilewide');
    // The fingerprint in groups of eight, so it can be read and compared.
    var code = el('div', 'jj-fpbox');
    (fpText ? fpText.match(/.{1,8}/g) : ['not available']).forEach(function (g) { code.appendChild(el('span', '', g)); });
    fp.insertBefore(code, fp.querySelector('.jj-ts'));
    if (fpText) {
      var btns = el('div', 'jj-tilebtns jj-fpbtns');
      var c1 = el('button', 'jj-tilebtn', 'Copy fingerprint');
      c1.type = 'button'; c1.addEventListener('click', function () { J.copy(fpText, c1); });
      var c2 = el('button', 'jj-tilebtn alt', 'Copy authorize command');
      c2.type = 'button';
      c2.addEventListener('click', function () { J.copy('sudo -u josjis josjis relay-authorize ' + fpText + ' main-panel', c2); });
      btns.appendChild(c1); btns.appendChild(c2);
      fp.insertBefore(btns, fp.querySelector('.jj-ts'));
    }
    tilesHost.appendChild(fp);
    var count = data.servers.length + 1;
    tilesHost.appendChild(J.tile('purple', 'Servers', count, count === 1 ? 'this one only' : 'under this panel'));
    var sel = data.selected === 'local' ? 'This server' : data.selected;
    var cur = J.tile('yellow', 'Managing', sel, 'Everything on the other pages is about this server.');
    cur.querySelector('.jj-tn').classList.add('jj-tnsmall');
    tilesHost.appendChild(cur);
  }

  function drawList() {
    listHost.textContent = '';
    var items = [{ name: 'This server', local: true }].concat(data.servers.map(function (s) { return s; }));
    J.paginate(listHost, items, function (s) {
      return s.local ? row('This server', '', data.selected === 'local', null) : row(s.name, s.addr, data.selected === s.name, s);
    }, { size: 8 });
    if (!data.enabled) { listHost.appendChild(el('div', 'jj-empty', 'Managing other servers is not available in this panel.')); }
  }

  // ---- Floating address ------------------------------------------------------
  function drawVip() {
    vipHost.textContent = '';
    var c = vipHost;
    var st = el('p', 'jj-dtext', !vip ? 'Loading…' : vip.error ? (vip.error === 403 ? 'Only administrators can change this.' : 'Could not read the state.')
      : !vip.installed ? 'Keepalived is not installed: install it from Components first.'
      : vip.configured ? 'On: ' + vip.address + ' on ' + vip.interface + ' as ' + vip.role + '. ' + (vip.holds_address ? 'This server holds the address now.' : 'The other server holds the address now.')
      : 'Off.');
    c.appendChild(st);
    var acts = el('div', 'jj-wptools jj-hooktools');
    if (vip && !vip.error && vip.installed) {
      var set = el('button', 'fm-btn fm-small fm-primary', vip.configured ? 'Change' : 'Set up…');
      set.type = 'button'; set.addEventListener('click', vipDialog);
      acts.appendChild(set);
      if (vip.configured) {
        var off = el('button', 'fm-btn fm-small', 'Turn off');
        off.type = 'button';
        off.addEventListener('click', function () { sendVip({ enabled: false }).then(function () { J.toast('Turned off.'); }).catch(fail); });
        acts.appendChild(off);
      }
    } else if (vip && vip.installed === false) {
      var a = el('a', 'fm-btn fm-small fm-primary', 'Open Components'); a.href = '/components'; acts.appendChild(a);
    }
    c.appendChild(acts);
  }
  function sendVip(body) {
    return J.confirm2FA().then(function () { return J.post('/api/v1/vip', body); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
      return loadVip();
    });
  }
  function vipDialog() {
    J.modal('Floating address', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Two servers share one address. The primary holds it; if its web server stops, the secondary takes it over within seconds. Do this on both servers with the same address, router id and secret, one as primary and one as secondary.'));
      var names = Object.keys((vip && vip.interfaces) || {});
      var ifHost = el('div', 'scopes');
      field(body, 'Network interface', ifHost);
      var ifPick = J.select(ifHost, { options: names.map(function (n) { return { value: n, label: n + ' (' + vip.interfaces[n].join(', ') + ')' }; }), value: vip.interface || names[0] || '', label: 'Network interface' });
      var addr = field(body, 'Floating address', input('10.0.0.100/24'));
      var rid = field(body, 'Router id', input('1 to 255, the same on both')); rid.inputMode = 'numeric';
      var roleHost = el('div', 'scopes');
      field(body, 'Role', roleHost);
      var role = J.select(roleHost, { options: [{ value: 'primary', label: 'Primary (holds the address)' }, { value: 'secondary', label: 'Secondary (takes over)' }], value: vip.role || 'primary', label: 'Role' });
      var secret = input('8 letters or digits, the same on both'); secret.maxLength = 8;
      field(body, 'Shared secret', secret);
      var gen = el('button', 'fm-btn fm-small', 'Generate a secret');
      gen.type = 'button';
      gen.addEventListener('click', function () {
        var a = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789', out = '', b = new Uint8Array(8);
        crypto.getRandomValues(b);
        for (var i = 0; i < 8; i++) { out += a[b[i] % a.length]; }
        secret.value = out;
      });
      secret.parentNode.appendChild(gen);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Turn on');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true; msg.textContent = '';
        sendVip({ enabled: true, interface: ifPick.value(), address: addr.value.trim(), router_id: parseInt(rid.value, 10) || 0, role: role.value(), secret: secret.value.trim() })
          .then(function () { close(); J.toast('Turned on.'); })
          .catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }
  function loadVip() { return J.get('/api/v1/vip').then(function (j) { vip = j || { error: true }; drawVip(); }); }

  // ---- Copy a site -----------------------------------------------------------
  function drawCopy() {
    copyHost.textContent = '';
    copyHost.appendChild(el('p', 'jj-dtext', 'Copies a site’s files and, for WordPress, its database to another server. The copy is built from scratch there: it never replaces a site that already exists, and the original stays where it is.'));
    if (copyBusy) { copyHost.appendChild(el('div', 'jj-wptask', copyBusy)); }
    var acts = el('div', 'jj-wptools jj-hooktools');
    var b = el('button', 'fm-btn fm-small fm-primary', 'Copy a site…');
    b.type = 'button'; b.disabled = !!copyBusy;
    b.addEventListener('click', copyDialog);
    acts.appendChild(b);
    copyHost.appendChild(acts);
  }
  function copyDialog() {
    J.modal('Copy a site', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'PHP and static sites. Install the same components (web server, PHP, MariaDB) on the target first.'));
      var opts = [{ value: 'local', label: 'This server' }].concat(data.servers.map(function (s) { return { value: s.name, label: s.name }; }));
      var fromHost = el('div', 'scopes'), toHost = el('div', 'scopes');
      field(body, 'From', fromHost);
      field(body, 'To', toHost);
      var from = J.select(fromHost, { options: opts, value: 'local', label: 'From' });
      var to = J.select(toHost, { options: opts, value: opts.length > 1 ? opts[1].value : 'local', label: 'To' });
      var dom = field(body, 'Site', input('blog.example.com')); dom.autocapitalize = 'none';
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Copy the site');
      go.type = 'button';
      go.addEventListener('click', function () {
        if (!dom.value.trim()) { msg.textContent = 'Type the site to copy.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () { return J.post('/api/v1/transfers', { from: from.value(), to: to.value(), domain: dom.value.trim() }); }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
          close();
          copyBusy = 'Copying ' + dom.value.trim() + '…'; drawCopy();
          pollCopy(r.data.job, dom.value.trim());
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }
  function pollCopy(id, domain) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { pollCopy(id, domain); }, 2500); return; }
      copyBusy = ''; drawCopy();
      if (j && j.state === 'ok') {
        J.modal('The copy is ready', function (body) { body.appendChild(el('p', 'jj-dtext', domain + ' is on the other server. Point its DNS there when you are ready.')); });
      } else {
        J.modal('The copy did not finish', function (body) { body.appendChild(el('p', 'jj-dtext', (j && j.error) || 'The copy did not finish.')); });
      }
    });
  }

  // ---- Page ------------------------------------------------------------------
  function build() {
    box.textContent = '';
    tilesHost = el('div', 'jj-tiles4 jj-tiles-servers');
    box.appendChild(tilesHost);
    var list = J.card('Servers you manage');
    var add = el('button', 'fm-btn fm-small fm-primary', 'Add server');
    add.type = 'button'; add.addEventListener('click', addServer);
    list.querySelector('.jj-card-head').appendChild(add);
    var hd = el('div', 'jj-svrow jj-thead');
    ['Server', 'Address', 'Status', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
    list.appendChild(hd);
    listHost = el('div', 'jj-wplist');
    list.appendChild(listHost);
    box.appendChild(list);
    var duo = el('div', 'jj-stduo jj-svduo');
    var vc = J.card('Floating address', 'Keeps the entry server reachable');
    vipHost = el('div', 'jj-svbody'); vc.appendChild(vipHost);
    var cc = J.card('Copy a site to another server');
    copyHost = el('div', 'jj-svbody'); cc.appendChild(copyHost);
    duo.appendChild(vc); duo.appendChild(cc);
    box.appendChild(duo);
    drawTiles(); drawList(); drawVip(); drawCopy();
  }

  function skeleton() {
    box.textContent = '';
    var tiles = el('div', 'jj-tiles4 jj-tiles-servers');
    var a = J.tile('lime', 'This panel’s fingerprint', null, ''); a.classList.add('jj-tilewide');
    tiles.appendChild(a); tiles.appendChild(J.tile('purple', 'Servers', '–', '')); tiles.appendChild(J.tile('yellow', 'Managing', '–', ''));
    box.appendChild(tiles);
  }

  function load() {
    return J.get('/api/v1/servers').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not load the servers.')); return; }
      data = j;
      if (!listHost || !listHost.isConnected) { build(); loadVip(); } else { drawTiles(); drawList(); }
    });
  }

  skeleton();
  load();
})();
