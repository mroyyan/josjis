// Activity of one website: who did what on it and how it went, newest first.
// Only the entry is shown: never the values that were set, nor addresses.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/activity$/.exec(window.location.pathname);
  var box = document.getElementById('activity');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/activity';
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  var RESULT = {
    ok: ['Done', 'jj-chk-ok'],
    started: ['Started', 'jj-chk-info'],
    failed: ['Failed', 'jj-chk-warn'],
    denied: ['Refused', 'jj-chk-warn']
  };
  var listHost = null, more = null;

  function stamp(ts) {
    var d = new Date(ts * 1000);
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ', ' + d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function row(e) {
    var r = el('div', 'jj-actrow');
    var t = el('span', 'jj-acttime', stamp(e.ts));
    t.title = new Date(e.ts * 1000).toLocaleString();
    r.appendChild(t);
    var what = el('div', 'jj-compname2');
    what.appendChild(el('strong', '', e.text || e.action));
    what.appendChild(el('small', '', 'by ' + (e.actor || 'unknown')));
    r.appendChild(what);
    var res = RESULT[e.result] || [e.result, 'jj-chk-info'];
    r.appendChild(el('span', 'jj-chkpill ' + res[1], res[0]));
    return r;
  }

  var all = [], next = 0;
  function render() {
    listHost.textContent = '';
    if (!all.length) {
      if (listHost._jjPager) { listHost._jjPager.hidden = true; }
      listHost.appendChild(el('div', 'jj-empty', 'Nothing has happened on this website yet.'));
    } else {
      J.paginate(listHost, all, row, { size: 10 });
    }
    more.hidden = !next;
  }

  function load(before) {
    if (more) { more.disabled = true; }
    return J.get(base + '?limit=50' + (before ? '&before=' + before : '')).then(function (j) {
      if (!j) { return; }
      if (j.error) {
        listHost.textContent = '';
        if (listHost._jjPager) { listHost._jjPager.hidden = true; }
        listHost.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only operators and administrators of this website can see its activity.' : 'Could not load the activity.'));
        more.hidden = true;
        return;
      }
      if (!before) { all = []; listHost._jjFirst = 0; }
      all = all.concat(j.entries || []);
      next = j.next || 0;
      more.disabled = false;
      more.onclick = function () { load(next); };
      render();
    });
  }

  var card = J.card('Activity', 'Changes, deploys, backups and tasks of this website. Who and when, never the values.');
  card.classList.add('jj-activity-card');
  var refresh = el('button', 'fm-btn fm-small', 'Refresh');
  refresh.type = 'button';
  refresh.addEventListener('click', function () { load(0); });
  card.querySelector('.jj-card-head').appendChild(refresh);
  listHost = el('div', 'jj-wplist');
  card.appendChild(listHost);
  more = el('button', 'fm-btn fm-small jj-actmore', 'Load older entries');
  more.type = 'button';
  more.hidden = true;
  card.appendChild(more);
  box.textContent = '';
  box.appendChild(card);
  load(0);
})();
