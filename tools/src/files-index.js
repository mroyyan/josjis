(function () {
  'use strict';
  var J = window.JJ;
  J.get('/api/v1/sites').then(function (j) {
    var list = document.getElementById('list');
    if (!j) { return; }
    list.textContent = '';
    if (j.error) { list.appendChild(J.el('div', 'u1qazhe3', j.error === 403 ? 'Only administrators can use the file manager.' : 'Could not list sites. Is the agent running?')); return; }
    var sites = (j.sites || []).filter(function (s) { return s.kind === 'php' || s.kind === 'static'; });
    document.getElementById('fcount').textContent = sites.length + (sites.length === 1 ? ' site' : ' sites');
    if (!sites.length) { list.appendChild(J.el('div', 'u1qazhe3 empty', 'No PHP or static sites yet.')); }
    sites.forEach(function (s) {
      var row = J.el('div', 'frow');
      var name = J.el('span', 'fn', s.domain);
      name.addEventListener('click', function () { window.location.assign('/sites/' + encodeURIComponent(s.domain) + '/files'); });
      row.appendChild(name);
      row.appendChild(J.el('span', 'fm', s.kind === 'php' ? 'PHP site' : 'Static site'));
      var b = J.el('button', 'udnaj25', 'Open');
      b.type = 'button';
      b.addEventListener('click', function () { window.location.assign('/sites/' + encodeURIComponent(s.domain) + '/files'); });
      row.appendChild(b);
      list.appendChild(row);
    });
  });
})();
