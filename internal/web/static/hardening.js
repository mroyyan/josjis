// Hardening: a score and the list of checks behind it.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sec');
  if (!box) { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var ICONS = { ok: 'M5 12.5l4.5 4.5L19 7', warn: 'M12 6v7M12 18h.01', info: 'M12 8h.01M12 12v5' };
  var PILL = { ok: 'Pass', warn: 'Needs attention', info: 'Tip' };

  function icon(status) {
    var s = el('span', 'jj-chkicon jj-chk-' + status);
    var ns = 'http://www.w3.org/2000/svg';
    var svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('width', '16'); svg.setAttribute('height', '16'); svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('fill', 'none'); svg.setAttribute('stroke', 'currentColor'); svg.setAttribute('stroke-width', '3');
    svg.setAttribute('stroke-linecap', 'round'); svg.setAttribute('stroke-linejoin', 'round');
    var p = document.createElementNS(ns, 'path');
    p.setAttribute('d', ICONS[status] || ICONS.info);
    svg.appendChild(p); s.appendChild(svg);
    return s;
  }

  // Tiles across the top: the score, what needs attention, what passed, and the tips.
  function summary(ok, warn, info, running) {
    var total = ok + warn;
    var score = total ? Math.round(100 * ok / total) : 0;
    var row = el('div', 'jj-tiles4 jj-tiles-score');
    var sc = J.tile('lime', 'Score', running ? '–' : score, running ? 'Checking…' : warn === 0 ? 'Everything we can check is in place.' : 'These checks only look. Nothing is changed for you.');
    sc.querySelector('.jj-tn').classList.add('jj-tnbig');
    var again = el('button', 'jj-tilebtn', 'Run again');
    again.type = 'button';
    again.addEventListener('click', function () { again.disabled = true; again.textContent = 'Checking…'; load(); });
    var bb = el('div', 'jj-tilebtns'); bb.appendChild(again); sc.appendChild(bb);
    row.appendChild(sc);
    row.appendChild(J.tile('orange', 'Needs attention', running ? '–' : warn, warn === 1 ? 'item to fix' : 'items to fix'));
    row.appendChild(J.tile('yellow', 'Passed', running ? '–' : ok, 'checks in place'));
    row.appendChild(J.tile('dark', 'Tips', running ? '–' : info, 'optional, not counted in the score'));
    return row;
  }

  function checksCard(checks) {
    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', 'Checks'));
    h.appendChild(el('span', 'jj-card-hint', checks.length + ' in all'));
    c.appendChild(h);
    var list = el('div', 'jj-wplist');
    c.appendChild(list);
    // What needs attention comes first.
    var order = { warn: 0, info: 1, ok: 2 };
    var sorted = checks.slice().sort(function (a, b) { return (order[a.status] - order[b.status]); });
    J.paginate(list, sorted, function (ch) {
      var r = el('div', 'jj-chkrow');
      r.appendChild(icon(ch.status));
      var t = el('div', 'jj-chktext');
      t.appendChild(el('div', 'jj-act-title', ch.title));
      t.appendChild(el('div', 'jj-act-sub', ch.detail));
      r.appendChild(t);
      r.appendChild(el('span', 'jj-chkpill jj-chk-' + ch.status, PILL[ch.status] || ch.status));
      return r;
    }, { size: 10 });
    return c;
  }

  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '16px'); return d; }
    box.textContent = '';
    box.appendChild(summary(0, 0, 0, true));
    var c = el('section', 'jj-card');
    c.appendChild(el('h2', 'd jj-card-title', 'Checks'));
    for (var i = 0; i < 4; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('55%')); r.appendChild(line('14%')); c.appendChild(r); }
    box.appendChild(c);
  }

  function load() {
    return J.get('/api/v1/security/hardening').then(function (j) {
      if (!j) { return; }
      box.textContent = '';
      if (j.error) { box.appendChild(el('div', 'jj-empty', 'Could not run the checks.')); return; }
      var ok = 0, warn = 0, info = 0;
      j.checks.forEach(function (c) { if (c.status === 'ok') { ok++; } else if (c.status === 'warn') { warn++; } else { info++; } });
      box.appendChild(summary(ok, warn, info, false));
      box.appendChild(checksCard(j.checks));
    });
  }

  skeleton();
  load();
})();
