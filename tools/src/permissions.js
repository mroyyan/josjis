// What the agent may do: every action it can run, who may start it, and how risky it is.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('sec');
  if (!box) { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var EFFECT = { reads: 'Reads only', changes: 'Changes things', destructive: 'Destructive' };
  var all = [], filter = 'all', query = '';
  var listEl = null, countEl = null;

  function matches(a) {
    if (filter === 'code' ? !a.sensitive : filter !== 'all' && a.effect !== filter) { return false; }
    if (!query) { return true; }
    return (a.action + ' ' + a.text).toLowerCase().indexOf(query) >= 0;
  }

  function row(a) {
    var r = el('div', 'jj-permrow');
    var t = el('div', 'jj-permtext');
    t.appendChild(el('div', 'jj-permname', a.action));
    t.appendChild(el('div', 'jj-act-sub', a.text));
    r.appendChild(t);
    r.appendChild(el('span', 'jj-chkpill jj-role-' + a.role, a.role.charAt(0).toUpperCase() + a.role.slice(1)));
    r.appendChild(el('span', 'jj-chkpill jj-eff-' + a.effect, EFFECT[a.effect] || a.effect));
    r.appendChild(el('span', 'jj-permcode' + (a.sensitive ? ' on' : ''), a.sensitive ? 'Code each time' : '–'));
    return r;
  }

  function redraw() {
    var items = all.filter(matches);
    countEl.textContent = items.length + (items.length === 1 ? ' action' : ' actions');
    listEl._jjFirst = 0;
    listEl.textContent = '';
    if (!items.length) {
      if (listEl._jjPager) { listEl._jjPager.hidden = true; }
      listEl.appendChild(el('div', 'jj-empty', 'Nothing matches.'));
      return;
    }
    J.paginate(listEl, items, row, { size: 12 });
  }

  function build() {
    box.textContent = '';
    var bento = el('div', 'jj-bento');
    var main = el('div', 'jj-bento-main');
    var side = el('div', 'jj-bento-side');
    var count = function (f) { return all.filter(f).length; };
    var lead = J.tile('lime', 'Actions', all.length, 'The panel never runs commands itself. It asks the agent for one of these fixed actions, and nothing else.');
    side.appendChild(lead);
    var pair = el('div', 'jj-tilerow');
    pair.appendChild(J.tile('yellow', 'Only read', count(function (a) { return a.effect === 'reads'; }), 'change nothing'));
    pair.appendChild(J.tile('orange', 'Destructive', count(function (a) { return a.effect === 'destructive'; }), 'remove things'));
    side.appendChild(pair);
    side.appendChild(J.tile('purple', 'Ask for a code', count(function (a) { return a.sensitive; }), 'a fresh authenticator code each time'));
    bento.appendChild(main); bento.appendChild(side);
    box.appendChild(bento);

    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', 'Actions'));
    countEl = el('span', 'jj-card-hint', '');
    h.appendChild(countEl);
    c.appendChild(h);
    var bar = el('div', 'jj-permbar');
    var search = el('input', 'field jj-permsearch');
    search.type = 'search'; search.placeholder = 'Search actions'; search.autocomplete = 'off'; search.spellcheck = false;
    search.addEventListener('input', function () { query = search.value.trim().toLowerCase(); redraw(); });
    bar.appendChild(search);
    var tabs = el('div', 'jj-permfilters');
    [['all', 'All'], ['reads', 'Reads only'], ['changes', 'Changes'], ['destructive', 'Destructive'], ['code', 'Needs a code']].forEach(function (f) {
      var b = el('button', 'jj-permfilter' + (f[0] === filter ? ' on' : ''), f[1]);
      b.type = 'button';
      b.addEventListener('click', function () {
        filter = f[0];
        Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); });
        redraw();
      });
      tabs.appendChild(b);
    });
    bar.appendChild(tabs);
    main.appendChild(bar); // the search and the filters sit above the table
    listEl = el('div', 'jj-wplist');
    c.appendChild(listEl);
    main.appendChild(c);
    redraw();
  }

  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '16px'); return d; }
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    head.appendChild(line('300px', '34px')); head.appendChild(line('420px', '14px'));
    box.appendChild(head);
    var c = el('section', 'jj-card');
    for (var i = 0; i < 5; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('60%')); r.appendChild(line('16%')); c.appendChild(r); }
    box.appendChild(c);
  }

  skeleton();
  J.get('/api/v1/security/permissions').then(function (j) {
    if (!j) { return; }
    if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only administrators can review agent permissions.' : 'Could not load the list.')); return; }
    all = j.actions || [];
    build();
  });
})();
