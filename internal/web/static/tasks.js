// Scheduled tasks of one website: a PHP script of the site or a WordPress task,
// run by a systemd timer as the site's own user.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/tasks$/.exec(window.location.pathname);
  var box = document.getElementById('tasks');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/tasks';
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var tasks = [], presets = [], listHost = null;

  var DAYS = [['Mon', 'Monday'], ['Tue', 'Tuesday'], ['Wed', 'Wednesday'], ['Thu', 'Thursday'], ['Fri', 'Friday'], ['Sat', 'Saturday'], ['Sun', 'Sunday']];
  function two(n) { return (n < 10 ? '0' : '') + n; }
  function scheduleText(s) {
    if (s.every === 'minutes') { return 'Every ' + (s.minutes === 1 ? 'minute' : s.minutes + ' minutes'); }
    if (s.every === 'hourly') { return 'Every hour at :' + two(s.minute || 0); }
    if (s.every === 'daily') { return 'Every day at ' + two(s.hour || 0) + ':' + two(s.minute || 0); }
    var d = DAYS.filter(function (x) { return x[0] === s.day; })[0];
    return 'Every ' + (d ? d[1] : s.day) + ' at ' + two(s.hour || 0) + ':' + two(s.minute || 0);
  }
  function what(t) { return t.kind === 'wp' ? (t.description || t.preset) : t.script + (t.args && t.args.length ? ' ' + t.args.join(' ') : ''); }

  function api(method, path, body) {
    return fetch(path, { method: method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: body ? JSON.stringify(body) : undefined })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function secured(fn) { return J.confirm2FA().then(function () { return J.withCode(fn); }); }

  function form(t) {
    var isNew = !t;
    t = t || { kind: 'php', schedule: { every: 'daily', hour: 3, minute: 0 }, timeout: 300, enabled: true, args: [] };
    J.modal(isNew ? 'New task' : 'Change task', function (body, close) {
      function row(label, node, hint) {
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        body.appendChild(r); return r;
      }
      var name = el('input', 'field'); name.value = t.name || ''; name.placeholder = 'Nightly report'; name.maxLength = 40; name.autocomplete = 'off';
      row('Name', name);
      var kindHost = el('div', 'scopes');
      var kind = J.select(kindHost, { options: [{ value: 'php', label: 'A PHP script of this site' }, { value: 'wp', label: 'A WordPress task' }], value: t.kind, label: 'What to run' });
      row('What to run', kindHost);
      var script = el('input', 'field'); script.value = t.script || ''; script.placeholder = 'cron/report.php'; script.autocomplete = 'off'; script.spellcheck = false;
      var scriptRow = row('Script', script, 'A .php file inside this site’s folder, for example cron/report.php. It runs as this site, with no access to other sites.');
      var args = el('input', 'field'); args.value = (t.args || []).join(' '); args.placeholder = '--full limit=10'; args.autocomplete = 'off'; args.spellcheck = false;
      var argsRow = row('Arguments (optional)', args, 'Up to five words, separated by spaces.');
      var presetHost = el('div', 'scopes');
      var preset = J.select(presetHost, { options: presets.map(function (p) { return { value: p.id, label: p.label }; }), value: t.preset || (presets[0] && presets[0].id), label: 'WordPress task' });
      var presetRow = row('WordPress task', presetHost);
      var everyHost = el('div', 'scopes');
      var every = J.select(everyHost, { options: [{ value: 'minutes', label: 'Every few minutes' }, { value: 'hourly', label: 'Every hour' }, { value: 'daily', label: 'Every day' }, { value: 'weekly', label: 'Every week' }], value: t.schedule.every, label: 'How often' });
      row('How often', everyHost);
      var minHost = el('div', 'scopes');
      var mins = J.select(minHost, { options: [1, 2, 5, 10, 15, 30].map(function (n) { return { value: String(n), label: 'Every ' + n + (n === 1 ? ' minute' : ' minutes') }; }), value: String(t.schedule.minutes || 5), label: 'Minutes' });
      var minRow = row('Every', minHost);
      var dayHost = el('div', 'scopes');
      var day = J.select(dayHost, { options: DAYS.map(function (d) { return { value: d[0], label: d[1] }; }), value: t.schedule.day || 'Mon', label: 'Day' });
      var dayRow = row('Day', dayHost);
      var time = el('input', 'field'); time.type = 'time'; time.value = two(t.schedule.hour || 0) + ':' + two(t.schedule.minute || 0);
      var timeRow = row('Time (server time)', time);
      var past = el('input', 'field'); past.type = 'number'; past.min = '0'; past.max = '59'; past.value = String(t.schedule.minute || 0);
      var pastRow = row('Minute of the hour', past);
      var limHost = el('div', 'scopes');
      var lim = J.select(limHost, { options: [60, 300, 900, 1800, 3600].map(function (n) { return { value: String(n), label: n < 3600 ? (n / 60) + ' minute' + (n > 60 ? 's' : '') : '1 hour' }; }), value: String(t.timeout || 300), label: 'Time limit' });
      row('Stop it after', limHost, 'A run that takes longer is stopped.');
      var onHost = el('div', 'scopes');
      var on = J.select(onHost, { options: [{ value: 'on', label: 'On' }, { value: 'off', label: 'Paused' }], value: t.enabled ? 'on' : 'off', label: 'State' });
      row('State', onHost);
      function refresh() {
        var k = kind.value(), e = every.value();
        scriptRow.hidden = argsRow.hidden = k !== 'php';
        presetRow.hidden = k !== 'wp';
        minRow.hidden = e !== 'minutes';
        dayRow.hidden = e !== 'weekly';
        timeRow.hidden = !(e === 'daily' || e === 'weekly');
        pastRow.hidden = e !== 'hourly';
      }
      [kindHost, everyHost].forEach(function (h) { h.addEventListener('change', refresh); });
      refresh();
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', isNew ? 'Add task' : 'Save'); go.type = 'button';
      go.addEventListener('click', function () {
        var e = every.value(), hm = (time.value || '00:00').split(':');
        var sc = { every: e };
        if (e === 'minutes') { sc.minutes = parseInt(mins.value(), 10); }
        if (e === 'hourly') { sc.minute = parseInt(past.value, 10) || 0; }
        if (e === 'daily' || e === 'weekly') { sc.hour = parseInt(hm[0], 10) || 0; sc.minute = parseInt(hm[1], 10) || 0; }
        if (e === 'weekly') { sc.day = day.value(); }
        var payload = { id: t.id || '', name: name.value.trim(), kind: kind.value(), schedule: sc, timeout: parseInt(lim.value(), 10), enabled: on.value() === 'on' };
        if (kind.value() === 'php') { payload.script = script.value.trim(); payload.args = args.value.trim() ? args.value.trim().split(/\s+/) : []; } else { payload.preset = preset.value(); }
        go.disabled = true; msg.textContent = '';
        secured(function () { return api('POST', base, payload); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not save the task.'); }
          close(); J.toast('The task is saved.'); load();
        }).catch(function (err) { go.disabled = false; msg.textContent = err.message === 'Cancelled.' ? '' : err.message; });
      });
      body.appendChild(go);
    });
  }

  function showLog(t) {
    J.get(base + '/' + t.id + '/log').then(function (j) {
      J.modal('Output of ' + t.name, function (body) {
        body.appendChild(el('pre', 'jj-logbox', (j && j.log && j.log.trim()) || 'Nothing has been recorded yet.'));
      });
    });
  }

  function runNow(t) {
    secured(function () { return api('POST', base + '/' + t.id + '/run'); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not start it.'); }
      J.toast('Started. Open the output in a moment.');
      setTimeout(load, 2500);
    }).catch(function (e) { if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  function remove(t) {
    J.modal('Delete “' + t.name + '”?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The task and its timer are removed. A run that is going on is stopped.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Delete task'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        secured(function () { return api('DELETE', base + '/' + t.id); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete.'); }
          close(); J.toast('Deleted.'); load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
      body.appendChild(go);
    });
  }

  var RESULT = { success: ['on', 'Succeeded'], failed: ['off', 'Failed'], running: ['pull', 'Running'], never: ['off', 'Not run yet'] };
  function row(t) {
    var r = el('div', 'jj-taskrow');
    var name = el('div', 'jj-compname2');
    name.appendChild(el('strong', '', t.name + (t.enabled ? '' : ' (paused)')));
    name.appendChild(el('small', '', what(t)));
    r.appendChild(name);
    r.appendChild(el('span', 'jj-taskwhen', scheduleText(t.schedule)));
    var last = el('div', 'jj-tasklast');
    var res = RESULT[t.result] || RESULT.never;
    last.appendChild(el('span', 'jj-dstate jj-dstate-' + res[0], res[1]));
    if (t.last_run) { last.appendChild(el('small', '', t.last_run)); }
    r.appendChild(last);
    var acts = el('div', 'jj-compacts');
    var run = el('button', 'fm-btn fm-small', 'Run now'); run.type = 'button'; run.addEventListener('click', function () { runNow(t); });
    var log = el('button', 'fm-btn fm-small', 'Output'); log.type = 'button'; log.addEventListener('click', function () { showLog(t); });
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn'); more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + t.name); more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      J.menu(wrap, [{ label: 'Change…', run: function () { form(t); } }, null, { label: 'Delete…', danger: true, run: function () { remove(t); } }]);
    });
    wrap.appendChild(more);
    acts.appendChild(run); acts.appendChild(log); acts.appendChild(wrap);
    r.appendChild(acts);
    return r;
  }

  function draw() {
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', tasks.length ? tasks.length + (tasks.length === 1 ? ' scheduled task' : ' scheduled tasks') : 'No scheduled tasks'));
    left.appendChild(el('div', 'jj-fwsub', 'Run a PHP script of this site or a WordPress task on a schedule. Each one runs as this site, in its own sandbox, with a time limit.'));
    top.appendChild(left);
    var add = el('button', 'fm-btn fm-primary', 'Add task'); add.type = 'button'; add.addEventListener('click', function () { form(null); });
    top.appendChild(add);
    head.appendChild(top);
    box.appendChild(head);
    var card = el('section', 'jj-card jj-complist');
    if (!tasks.length) { card.appendChild(el('div', 'jj-empty', 'Nothing is scheduled. Add a task, for example a nightly script or a WordPress clean-up.')); }
    else {
      var hd = el('div', 'jj-taskrow jj-thead');
      ['Task', 'When', 'Last run', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
      card.appendChild(hd);
      listHost = el('div', 'jj-complistbody');
      tasks.forEach(function (t) { listHost.appendChild(row(t)); });
      card.appendChild(listHost);
    }
    box.appendChild(card);
  }

  function load() {
    return J.get(base).then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not load the tasks. Is the agent running?')); return; }
      tasks = j.tasks || []; presets = j.presets || [];
      draw();
    });
  }
  load();
})();
