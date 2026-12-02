// The request filter of one website, a card on the Access tab: a mode (off,
// log only, block) and rule groups from a fixed list. Every change is
// confirmed with the second factor.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/access$/.exec(window.location.pathname);
  var box = document.getElementById('filter');
  if (!m || !box || !J) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/filter';
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var cur = null, busy = false;
  var MODES = { off: 'Off', log: 'Log only', block: 'Block' };

  function api(method, path, body) {
    return fetch(path, { method: method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: body ? JSON.stringify(body) : undefined })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }

  function save(body) {
    if (busy) { return Promise.reject(new Error('Wait for the change that is being applied.')); }
    busy = true;
    return J.confirm2FA().then(function () { return J.withCode(function () { return api('PUT', base, body); }); }).then(function (r) {
      busy = false;
      if (r.status !== 200) { throw new Error(r.data.error || 'The change could not be applied.'); }
      cur = r.data;
      J.toast(body.mode === 'off' ? 'The request filter is off.' : 'The request filter is in place.');
      draw();
    }, function (e) { busy = false; throw e; });
  }

  function groupRow(g, on, change) {
    var r = el('div', 'jj-act jj-filtergroup');
    var t = el('div', 'jj-act-text');
    var title = el('div', 'jj-act-title', g.title);
    if (g.heuristic) { title.appendChild(el('span', 'jj-filtertag', 'may refuse real visitors')); }
    if (g.default) { title.appendChild(el('span', 'jj-filtertag jj-filterdef', 'recommended')); }
    t.appendChild(title);
    t.appendChild(el('div', 'jj-act-sub', g.help));
    var more = el('details', 'jj-filterrules');
    more.appendChild(el('summary', '', g.rules.length + (g.rules.length === 1 ? ' rule' : ' rules')));
    var ul = el('ul', '');
    g.rules.forEach(function (x) { ul.appendChild(el('li', '', x.what + (x.php_only ? ' (PHP sites only)' : ''))); });
    more.appendChild(ul);
    t.appendChild(more);
    r.appendChild(t);
    var sw = el('button', 'jj-switch' + (on ? ' on' : ''));
    sw.type = 'button'; sw.setAttribute('role', 'switch'); sw.setAttribute('aria-checked', on ? 'true' : 'false'); sw.setAttribute('aria-label', g.title);
    sw.appendChild(el('span', 'jj-knob'));
    sw.addEventListener('click', function () {
      on = !on;
      sw.classList.toggle('on', on); sw.setAttribute('aria-checked', on ? 'true' : 'false');
      change();
    });
    r.appendChild(sw);
    return { row: r, on: function () { return on; } };
  }

  function draw() {
    box.textContent = '';
    var c = J.card('Request filter', cur.active ? MODES[cur.mode] + ' · ' + cur.groups.length + ' of ' + cur.available_groups.length + ' groups' : (cur.mode !== 'off' ? MODES[cur.mode] + ' (not applied)' : 'Off'));
    c.classList.add('jj-filtercard');
    c.appendChild(el('p', 'jj-act-sub', 'Refuses requests that look like attacks with "403 Forbidden", before the password, the address rules and the page cache. The rules are a fixed list built into Josjis; you choose groups. Certificate renewals are never refused.'));

    var modeRow = el('div', 'jj-act jj-protset');
    var mt = el('div', 'jj-act-text');
    mt.appendChild(el('div', 'jj-act-title', 'Mode'));
    mt.appendChild(el('div', 'jj-act-sub', cur.log_available ? 'Log only writes matches to ' + cur.log_file + ' and lets the requests through: try it for a few days before blocking.' : 'Log only is not available on Caddy: the filter is off or blocks.'));
    modeRow.appendChild(mt);
    var host = el('div', 'protpick jj-protpick');
    modeRow.appendChild(host);
    c.appendChild(modeRow);
    var mode = J.select(host, { options: cur.modes.map(function (x) { return { value: x, label: MODES[x] || x }; }), value: cur.modes.indexOf(cur.mode) >= 0 ? cur.mode : 'off', label: 'Mode' });

    var start = cur.mode === 'off' ? cur.default_groups : cur.groups;
    var list = el('div', 'jj-filterlist');
    var rows = [];
    cur.available_groups.forEach(function (g) {
      if (!g.available) { return; }
      var x = groupRow(g, start.indexOf(g.id) >= 0, check);
      x.id = g.id;
      rows.push(x);
      list.appendChild(x.row);
    });
    c.appendChild(list);
    (cur.notes || []).forEach(function (n) { c.appendChild(el('div', 'jj-fhint', n)); });

    var bar = el('div', 'jj-applybar');
    bar.appendChild(el('span', 'jj-applyhint', 'Changes apply after you confirm with your authenticator code.'));
    var right = el('div', 'jj-compacts');
    var reset = el('button', 'fm-btn', 'Recommended groups'); reset.type = 'button';
    reset.addEventListener('click', function () {
      rows.forEach(function (x) {
        var want = cur.default_groups.indexOf(x.id) >= 0;
        if (x.on() !== want) { x.row.querySelector('.jj-switch').click(); }
      });
    });
    var btn = el('button', 'fm-btn fm-primary', 'Apply changes'); btn.type = 'button'; btn.disabled = true;
    right.appendChild(reset); right.appendChild(btn);
    bar.appendChild(right);
    c.appendChild(bar);
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);

    function chosen() { return rows.filter(function (x) { return x.on(); }).map(function (x) { return x.id; }); }
    function check() {
      var off = mode.value() === 'off';
      list.hidden = off; reset.hidden = off;
      var changed = mode.value() !== cur.mode || (!off && chosen().join(',') !== cur.groups.join(','));
      btn.disabled = !changed || (!off && chosen().length === 0);
      bar.classList.toggle('on', changed);
    }
    host.addEventListener('change', check);
    btn.addEventListener('click', function () {
      btn.disabled = true; msg.textContent = '';
      var body = { mode: mode.value() };
      if (body.mode !== 'off') { body.groups = chosen(); }
      save(body).catch(function (e) { if (e && e.message !== 'Cancelled.') { msg.textContent = e.message; } check(); });
    });
    check();
    box.appendChild(c);
  }

  J.get(base).then(function (j) {
    if (!j) { return; }
    if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not load the request filter.')); return; }
    cur = j;
    draw();
  });
})();
