(function () {
  'use strict';
  var J = window.JJ;
  var list = document.getElementById('perms');
  var EFFECT = { reads: 'Reads only', changes: 'Changes things', destructive: 'Destructive' };

  J.get('/api/v1/security/permissions').then(function (j) {
    if (!j) { return; }
    list.textContent = '';
    if (j.error) { list.appendChild(J.el('div', 'uz70www', j.error === 403 ? 'Only administrators can review agent permissions.' : 'Could not load the list.')); return; }
    document.getElementById('n-actions').textContent = String(j.actions.length);
    j.actions.forEach(function (a) {
      var r = J.el('div', 'u1pq81eu');
      r.appendChild(J.el('span', 'm upyydpq', a.action));
      r.appendChild(J.el('span', 'ui88cu9', a.text));
      var role = J.el('span', 'u21y21v');
      role.appendChild(J.el('span', a.role === 'admin' ? 'u8e8gj0' : 'u1msabpf', a.role.charAt(0).toUpperCase() + a.role.slice(1)));
      r.appendChild(role);
      r.appendChild(J.el('span', 'u1u6fv05', a.sensitive ? 'Yes, every time' : 'No'));
      r.appendChild(J.el('span', 'm u1qkuxx4', EFFECT[a.effect] || a.effect));
      list.appendChild(r);
    });
  });
})();
