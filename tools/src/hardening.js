(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('checks');

  function icon(cls, path) {
    var s = J.el('span', cls);
    var ns = 'http://www.w3.org/2000/svg';
    var svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('width', '14'); svg.setAttribute('height', '14'); svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('fill', 'none'); svg.setAttribute('stroke', '#111'); svg.setAttribute('stroke-width', '3.2');
    svg.setAttribute('stroke-linecap', 'round'); svg.setAttribute('stroke-linejoin', 'round');
    var p = document.createElementNS(ns, 'path');
    p.setAttribute('d', path);
    svg.appendChild(p);
    s.appendChild(svg);
    return s;
  }

  function row(c) {
    var bad = c.status === 'warn';
    var r = J.el('div', 'u14z0054');
    r.appendChild(icon(bad ? 'uqbdqsn' : 'u7m9h1x', bad ? 'M12 6v7M12 18h.01' : 'M5 12.5l4.5 4.5L19 7'));
    var t = J.el('div', 'u1vcuwtj');
    t.appendChild(J.el('div', 'ur0wsim', c.title));
    t.appendChild(J.el('div', 'uzsaurg', c.detail));
    r.appendChild(t);
    r.appendChild(J.el('span', bad ? 'uwghqrb' : 'uepev9t', bad ? 'Fix' : c.status === 'info' ? 'Tip' : 'Pass'));
    r.appendChild(J.el('span'));
    return r;
  }

  function load() {
    return J.get('/api/v1/security/hardening').then(function (j) {
      if (!j) { return; }
      list.textContent = '';
      if (j.error) { list.appendChild(J.el('div', 'u1qazhe3', 'Could not run the checks.')); return; }
      var ok = 0, warn = 0;
      j.checks.forEach(function (c) {
        if (c.status === 'ok') { ok++; } else if (c.status === 'warn') { warn++; }
        list.appendChild(row(c));
      });
      var total = ok + warn;
      document.getElementById('score').textContent = total ? String(Math.round(100 * ok / total)) : '–';
      document.getElementById('score-note').textContent = warn === 0 ? 'Everything we can check is in place.' :
        warn + (warn === 1 ? ' item needs' : ' items need') + ' attention. These checks only look; nothing is changed for you.';
      document.getElementById('checked').textContent = 'Just now';
    });
  }
  document.getElementById('rerun').addEventListener('click', load);
  load();
})();
