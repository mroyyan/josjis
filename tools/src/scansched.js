// Scheduled malware scan of one website, shown under its Protection page: when
// it runs, with which scanner, and what the last run found.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/protect$/.exec(window.location.pathname);
  var prot = document.getElementById('prot');
  if (!m || !prot) { return; }
  var site = decodeURIComponent(m[1]);
  var path = '/api/v1/sites/' + encodeURIComponent(site) + '/scan/schedule';
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var host = document.getElementById('scansched');
  if (!host) {
    host = el('div', 'jj-ov jj-scansched');
    host.id = 'scansched';
    host.setAttribute('data-jj-page', '');
    prot.parentNode.insertBefore(host, prot.nextSibling);
  }
  var DAYS = [['Mon', 'Monday'], ['Tue', 'Tuesday'], ['Wed', 'Wednesday'], ['Thu', 'Thursday'], ['Fri', 'Friday'], ['Sat', 'Saturday'], ['Sun', 'Sunday']];

  function put(body) {
    return fetch(path, { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify(body) })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }

  function lastRun(c, last) {
    if (!last) { c.appendChild(el('div', 'jj-act-sub', 'No scheduled scan has run yet.')); return; }
    var when = new Date(last.at * 1000).toLocaleString();
    var line = el('div', 'jj-scanlast');
    var st = last.error ? ['off', 'Failed'] : last.clean ? ['on', 'Clean'] : ['off', last.count + (last.count === 1 ? ' suspicious file' : ' suspicious files')];
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + st[0], st[1]));
    line.appendChild(el('small', '', 'Last run ' + when + (last.engine ? ' · ' + (last.engine === 'clamav' ? 'ClamAV' : 'built-in scanner') : '')));
    c.appendChild(line);
    if (last.error) { c.appendChild(el('div', 'jj-act-sub', last.error)); }
    if (last.note) { c.appendChild(el('div', 'jj-act-sub', last.note)); }
    if (last.findings && last.findings.length) {
      c.appendChild(el('pre', 'jj-logbox jj-scanfound', last.findings.map(function (f) { return f.path + ' — ' + f.rule; }).join('\n') + (last.count > last.findings.length ? '\n…' : '')));
    }
    if (last.clean) { c.appendChild(el('div', 'jj-act-sub', 'A clean result is not proof: scanners know known signs only.')); }
  }

  function draw(j) {
    host.textContent = '';
    var sc = j.schedule;
    var c = J.card('Scheduled malware scan', 'An alert goes to your webhook when something is found');
    function row(label, node) {
      var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); c.appendChild(r); return r;
    }
    var onHost = el('div', 'scopes');
    var on = J.select(onHost, { options: [{ value: 'on', label: 'On' }, { value: 'off', label: 'Off' }], value: sc.enabled ? 'on' : 'off', label: 'Scheduled scan' });
    row('Scheduled scan', onHost);
    var engHost = el('div', 'scopes');
    var eng = J.select(engHost, { options: [{ value: 'clamav', label: 'ClamAV (needs about 1.2 GB of free memory)' }, { value: 'builtin', label: 'Built-in scanner (nothing to install)' }], value: sc.engine, label: 'Scanner' });
    row('Scanner', engHost);
    var evHost = el('div', 'scopes');
    var ev = J.select(evHost, { options: [{ value: 'daily', label: 'Every day' }, { value: 'weekly', label: 'Every week' }], value: sc.every, label: 'How often' });
    row('How often', evHost);
    var dayHost = el('div', 'scopes');
    var day = J.select(dayHost, { options: DAYS.map(function (d) { return { value: d[0], label: d[1] }; }), value: sc.day || 'Sun', label: 'Day' });
    var dayRow = row('Day', dayHost);
    var time = el('input', 'field'); time.type = 'time'; time.value = sc.time || '04:00';
    row('Time (server time)', time);
    function refresh() { dayRow.hidden = ev.value() !== 'weekly'; }
    evHost.addEventListener('change', refresh);
    refresh();
    c.appendChild(el('div', 'jj-act-sub', 'Without ClamAV, or when the server has too little free memory, the built-in scanner runs instead. Scans run one at a time.'));
    var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); c.appendChild(msg);
    var save = el('button', 'fm-btn fm-primary', 'Save schedule'); save.type = 'button';
    save.addEventListener('click', function () {
      var body = { enabled: on.value() === 'on', engine: eng.value(), every: ev.value(), time: time.value || '04:00' };
      if (body.every === 'weekly') { body.day = day.value(); }
      save.disabled = true; msg.textContent = '';
      put(body).then(function (r) {
        save.disabled = false;
        if (r.status !== 200) { msg.textContent = (r.data && r.data.error) || 'Could not save the schedule.'; return; }
        J.toast(body.enabled ? 'The scan is scheduled.' : 'The scheduled scan is off.');
      });
    });
    c.appendChild(save);
    var lastCard = J.card('Last scheduled scan');
    lastRun(lastCard, j.last);
    host.appendChild(c);
    host.appendChild(lastCard);
  }

  J.get(path).then(function (j) {
    if (!j || j.error) { return; }
    draw(j);
  });
})();
