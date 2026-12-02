(function () {
  'use strict';
  var J = window.JJ;
  var rows = document.getElementById('rows');
  var entries = [];
  var filter = 'all';

  // Only a refused or failed step is a warning; a step that was just started is not.
  function bad(e) { return e.result === 'denied' || e.result === 'failed'; }
  function level(e) { return bad(e) ? ['WARN', 'uigk287'] : ['INFO', 'u1uzlzdr']; }

  function line(e) {
    var d = new Date(e.ts * 1000);
    var t = d.toLocaleTimeString([], { hour12: false });
    var text = [e.ip, e.actor || '-', e.action, e.target].filter(Boolean).join(' ');
    var lv = level(e);
    var r = J.el('div', 'unixi6k');
    r.appendChild(J.el('span', 'uju6uv2', t));
    r.appendChild(J.el('span', lv[1], lv[0]));
    r.appendChild(J.el('span', 'u1gzxc7w', text));
    return r;
  }

  function render() {
    rows.textContent = '';
    var shown = entries.filter(function (e) { return filter === 'all' || bad(e); });
    if (!shown.length) { rows.appendChild(J.el('div', 'u1gzxc7w', 'Nothing to show.')); }
    shown.forEach(function (e) { rows.appendChild(line(e)); });
    document.getElementById('n-all').textContent = String(entries.length);
    document.getElementById('n-denied').textContent = String(entries.filter(bad).length);
    var counts = {};
    entries.forEach(function (e) { if (e.ip) { counts[e.ip] = (counts[e.ip] || 0) + 1; } });
    var ips = document.getElementById('ips');
    ips.textContent = '';
    Object.keys(counts).sort(function (a, b) { return counts[b] - counts[a]; }).slice(0, 5).forEach(function (ip) {
      var r = J.el('div', 'u1q9y9yu');
      r.appendChild(J.el('span', 'm uckcaff', ip));
      r.appendChild(J.el('span', 'u17jb6qs', String(counts[ip])));
      ips.appendChild(r);
    });
  }

  function load() {
    J.get('/api/v1/audit?limit=500').then(function (j) {
      if (!j) { return; }
      if (j.error) {
        rows.textContent = '';
        rows.appendChild(J.el('div', 'u1gzxc7w', j.error === 403 ? 'Only administrators can read the audit log.' : 'Could not load the audit log.'));
        return;
      }
      entries = j.entries || [];
      render();
    });
  }

  Array.prototype.forEach.call(document.querySelectorAll('[data-filter]'), function (b) {
    b.addEventListener('click', function () {
      filter = b.getAttribute('data-filter');
      Array.prototype.forEach.call(document.querySelectorAll('[data-filter]'), function (x) {
        x.className = x === b ? 'uqjpc7y' : 'u10caeml';
      });
      render();
    });
  });
  document.getElementById('refresh').addEventListener('click', load);
  load();
})();
