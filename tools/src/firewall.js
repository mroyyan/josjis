// The firewall: whether it is on, the rules, and the safety net for a change.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sec');
  if (!box) { return; }
  var timer = null, state = null, busy = false;
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  function request(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (r) { return r.json().catch(function () { return {}; }).then(function (d) { return { status: r.status, data: d }; }); });
  }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  function card(title, hint) {
    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', title));
    if (hint) { h.appendChild(el('span', 'jj-card-hint', hint)); }
    c.appendChild(h);
    return c;
  }

  // ---- Actions ---------------------------------------------------------------
  function change(btn, label, fn) {
    if (busy) { return; }
    busy = true;
    var old = btn.textContent;
    btn.disabled = true; btn.textContent = label;
    J.confirm2FA().then(fn).then(function () { return load(); }).catch(fail).then(function () { busy = false; btn.disabled = false; btn.textContent = old; });
  }
  function toggle(btn) {
    var on = !state.enabled;
    change(btn, on ? 'Turning on…' : 'Turning off…', function () {
      return J.withCode(function () { return request('POST', '/api/v1/firewall/' + (on ? 'enable' : 'disable')); }).then(function (x) {
        if (x.status !== 200) { throw new Error(x.data.error || 'Could not change the firewall.'); }
      });
    });
  }
  function removeRule(r) {
    J.modal('Remove this rule?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Port ' + r.port + ' (' + r.proto.toUpperCase() + ', ' + (r.label || 'no label') + ') is closed again. The change is live for a short while and you can undo it.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove rule');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.withCode(function () { return request('DELETE', '/api/v1/firewall/rules/' + encodeURIComponent(r.id)); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not remove the rule.'); }
          close(); return load();
        }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }
  function addRule() {
    J.modal('Add a rule', function (body, close) {
      function row(label, node, hint) {
        var r = el('div', 'jj-frow');
        r.appendChild(el('label', 'jj-flabel', label));
        r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        body.appendChild(r);
      }
      body.appendChild(el('p', 'jj-dtext', 'Lets traffic in on one port. Everything else stays closed while the firewall is on.'));
      var port = el('input', 'field'); port.inputMode = 'numeric'; port.placeholder = '443'; port.autocomplete = 'off'; port.maxLength = 5;
      var protoHost = el('div', 'scopes');
      var proto = J.select(protoHost, { options: [{ value: 'tcp', label: 'TCP' }, { value: 'udp', label: 'UDP' }], value: 'tcp', label: 'Protocol' });
      var pair = el('div', 'jj-pair');
      var a = el('div'); a.appendChild(el('label', 'jj-flabel', 'Port')); a.appendChild(port);
      var b = el('div'); b.appendChild(el('label', 'jj-flabel', 'Protocol')); b.appendChild(protoHost);
      pair.appendChild(a); pair.appendChild(b);
      var pr = el('div', 'jj-frow'); pr.appendChild(pair); body.appendChild(pr);
      var source = el('input', 'field'); source.placeholder = 'Anywhere'; source.autocomplete = 'off'; source.spellcheck = false;
      row('Allowed from', source, 'An address or a range such as 203.0.113.0/24. Leave empty for anywhere.');
      var label = el('input', 'field'); label.placeholder = 'Web server'; label.autocomplete = 'off'; label.maxLength = 40;
      row('Label', label, 'Only to remember what it is for.');
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Add rule');
      go.type = 'button';
      function start() {
        var n = parseInt(port.value, 10);
        if (!(n >= 1 && n <= 65535)) { msg.textContent = 'The port is a number from 1 to 65535.'; port.focus(); return; }
        go.disabled = true; msg.textContent = '';
        J.withCode(function () {
          return J.post('/api/v1/firewall/rules', { proto: proto.value(), port: n, source: source.value.trim(), label: label.value.trim() });
        }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not add the rule.'); }
          close(); return load();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      }
      go.addEventListener('click', start);
      body.appendChild(go);
      port.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') { start(); } });
      setTimeout(function () { port.focus(); }, 0);
    });
  }

  // ---- Page ------------------------------------------------------------------
  function chip(text, cls) { return el('span', 'jj-wpchip' + (cls ? ' ' + cls : ''), text); }

  // The tiles on the left: the state of the firewall, the port that is always open, and a change waiting to be kept.
  function tiles(j) {
    var shown = j.pending ? j.pending : j;
    var side = el('div', 'jj-bento-side jj-fwside');
    var on = j.installed && shown.enabled;
    var st = J.tile('lime', 'Firewall', !j.installed ? 'Not installed' : on ? 'On' : 'Off',
      !j.installed ? 'Install nftables from Components first.'
        : on ? 'Everything is closed except the rules on the right.'
        : 'Everything on this server is reachable. Add the rules you need, then turn it on.');
    st.querySelector('.jj-tn').classList.add(j.installed ? 'jj-tnbig' : 'jj-tnsmall');
    var btns = el('div', 'jj-tilebtns');
    if (!j.installed) {
      var a = el('a', 'jj-tilebtn', 'Open Components');
      a.href = '/components';
      btns.appendChild(a);
    } else {
      var b = el('button', 'jj-tilebtn', on ? 'Turn off' : 'Turn on');
      b.type = 'button';
      b.addEventListener('click', function () { toggle(b); });
      btns.appendChild(b);
    }
    st.appendChild(btns);
    side.appendChild(st);
    var pair = el('div', 'jj-tilerow');
    pair.appendChild(J.tile('purple', 'SSH port', j.ssh_ports.join(', '), 'Always open'));
    pair.appendChild(J.tile('yellow', 'Rules', shown.rules.length, shown.rules.length === 1 ? 'rule you added' : 'rules you added'));
    side.appendChild(pair);
    side.appendChild(pendingTile(j.pending));
    return side;
  }

  // A change is live but not yet kept: it goes back by itself unless confirmed.
  function pendingTile(p) {
    var tl = J.tile('dark', 'Pending change', p ? null : 'None', p ? '' : 'A change to the rules is live for a short while, and goes back by itself unless you keep it.');
    if (!p) { tl.querySelector('.jj-tn').classList.add('jj-tnsmall'); return tl; }
    var t = el('div', 'jj-ts', '');
    tl.appendChild(t);
    var btns = el('div', 'jj-tilebtns');
    var ok = el('button', 'jj-tilebtn', 'Keep this change');
    ok.type = 'button';
    var undo = el('button', 'jj-tilebtn alt', 'Undo');
    undo.type = 'button';
    btns.appendChild(ok); btns.appendChild(undo);
    tl.appendChild(btns);
    function tick() {
      var left = p.expires - Math.floor(Date.now() / 1000);
      if (left <= 0) { clearInterval(timer); timer = null; load(); return; }
      t.textContent = 'This change is live. If you can still reach the panel, keep it. It is undone in ' + left + ' s.';
    }
    if (timer) { clearInterval(timer); }
    tick(); timer = setInterval(tick, 1000);
    ok.addEventListener('click', function () {
      request('POST', '/api/v1/firewall/confirm').then(function (x) {
        if (x.status !== 200) { J.toast(x.data.error || 'Could not confirm.', true); return; }
        J.toast('Kept. It also loads at boot.'); load();
      });
    });
    undo.addEventListener('click', function () {
      request('POST', '/api/v1/firewall/cancel').then(function () { J.toast('Undone.'); load(); });
    });
    return tl;
  }

  function rulesCard(j) {
    var shown = j.pending ? j.pending : j;
    var c = card('Rules', 'Allowed traffic');
    var head = el('div', 'jj-wptools jj-fwtools');
    var add = el('button', 'fm-btn fm-small', 'Add rule');
    add.type = 'button'; add.disabled = !j.installed;
    add.addEventListener('click', addRule);
    head.appendChild(add);
    c.querySelector('.jj-card-head').appendChild(head);
    var hd = el('div', 'jj-secrow jj-thead');
    ['Port', 'Service', 'From', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
    c.appendChild(hd);
    var list = el('div', 'jj-wplist');
    c.appendChild(list);
    function row(r, removable) {
      var d = el('div', 'jj-secrow');
      d.appendChild(el('span', 'jj-tcell jj-tmono', String(r.port)));
      var s = el('span', 'jj-tcell');
      s.appendChild(el('strong', '', r.label || 'Port ' + r.port));
      s.appendChild(el('small', 'jj-tsub', r.proto.toUpperCase()));
      d.appendChild(s);
      d.appendChild(el('span', 'jj-tcell jj-tmono', r.source || 'Anywhere'));
      var act = el('span', 'jj-tcell jj-tacts');
      if (removable) {
        var b = el('button', 'fm-btn fm-small', 'Remove');
        b.type = 'button';
        b.addEventListener('click', function () { removeRule(r); });
        act.appendChild(b);
      } else { act.appendChild(el('span', 'jj-wpchip', 'Always on')); }
      d.appendChild(act);
      return d;
    }
    var items = [{ port: j.ssh_ports.join(', '), label: 'SSH', proto: 'tcp', source: '', fixed: true }].concat(shown.rules);
    J.paginate(list, items, function (r) { return row(r, !r.fixed); }, { size: 10 });
    return c;
  }

  function render(j) {
    state = j.pending ? j.pending : j;
    state.installed = j.installed;
    box.textContent = '';
    var bento = el('div', 'jj-bento jj-bento-rev');
    bento.appendChild(tiles(j));
    var main = el('div', 'jj-bento-main');
    main.appendChild(rulesCard(j));
    bento.appendChild(main);
    box.appendChild(bento);
  }

  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '16px'); return d; }
    box.textContent = '';
    var bento = el('div', 'jj-bento jj-bento-rev');
    var side = el('div', 'jj-bento-side jj-fwside');
    side.appendChild(J.tile('lime', 'Firewall', '–', ''));
    side.appendChild(J.tile('dark', 'Pending change', null, ''));
    bento.appendChild(side);
    var main = el('div', 'jj-bento-main');
    var c = card('Rules');
    for (var i = 0; i < 3; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('50%')); r.appendChild(line('18%')); c.appendChild(r); }
    main.appendChild(c);
    bento.appendChild(main);
    box.appendChild(bento);
  }

  function load() {
    return J.get('/api/v1/firewall').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not read the firewall. Is the agent running?')); return; }
      render(j);
    });
  }

  skeleton();
  load();
})();
