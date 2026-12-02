// Long-running processes of one website (queue workers, consumers): a script of
// the site run by systemd as the site's own user, restarted when it fails.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/processes$/.exec(window.location.pathname);
  var box = document.getElementById('processes');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site) + '/processes';
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var procs = [], runtime = 'php', max = 10, timer = null;

  var EXT = { php: '.php', node: '.js', python: '.py' };
  var EXAMPLE = { php: 'workers/queue.php', node: 'dist/worker.js', python: 'tasks/worker.py' };
  var RUNS = { php: 'PHP', node: 'Node.js', python: 'Python', go: 'the Go app' };

  function api(method, path, body) {
    return fetch(path, { method: method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: body ? JSON.stringify(body) : undefined })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function secured(fn) { return J.confirm2FA().then(function () { return J.withCode(fn); }); }
  function what(p) { return (runtime === 'go' ? 'app' : p.script) + (p.args && p.args.length ? ' ' + p.args.join(' ') : ''); }
  function since(s) {
    if (!s) { return ''; }
    if (s < 60) { return s + ' s'; }
    if (s < 3600) { return Math.floor(s / 60) + ' min'; }
    if (s < 86400) { return Math.floor(s / 3600) + ' h ' + Math.floor((s % 3600) / 60) + ' min'; }
    return Math.floor(s / 86400) + ' d ' + Math.floor((s % 86400) / 3600) + ' h';
  }

  function form(p) {
    var isNew = !p;
    p = p || { memory: 256, enabled: true, args: [] };
    J.modal(isNew ? 'New process' : 'Change process', function (body, close) {
      function row(label, node, hint) {
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node);
        if (hint) { r.appendChild(el('div', 'jj-fhint', hint)); }
        body.appendChild(r); return r;
      }
      var name = el('input', 'field'); name.value = p.name || ''; name.placeholder = 'Queue worker'; name.maxLength = 40; name.autocomplete = 'off';
      row('Name', name);
      var script = el('input', 'field'); script.value = p.script || ''; script.placeholder = EXAMPLE[runtime] || ''; script.autocomplete = 'off'; script.spellcheck = false;
      if (runtime !== 'go') {
        row('Script', script, 'A ' + EXT[runtime] + ' file inside this site, for example ' + EXAMPLE[runtime] + ', run with ' + RUNS[runtime] + '. Letters, digits and . _ - / only.');
      }
      var args = el('input', 'field'); args.value = (p.args || []).join(' '); args.placeholder = runtime === 'go' ? 'worker' : '--queue=default'; args.autocomplete = 'off'; args.spellcheck = false;
      row('Arguments (optional)', args, 'Up to five words, separated by spaces.' + (runtime === 'go' ? ' They are given to the app, which runs as a second copy.' : ''));
      var memHost = el('div', 'scopes');
      var mem = J.select(memHost, { options: [64, 128, 256, 512, 1024].map(function (n) { return { value: String(n), label: n < 1024 ? n + ' MB' : '1 GB' }; }), value: String(p.memory || 256), label: 'Memory limit' });
      row('Memory limit', memHost, 'Past this it is stopped and started again.');
      var onHost = el('div', 'scopes');
      var on = J.select(onHost, { options: [{ value: 'on', label: 'Running, also after a restart of the server' }, { value: 'off', label: 'Stopped' }], value: p.enabled ? 'on' : 'off', label: 'State' });
      row('State', onHost);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', isNew ? 'Add process' : 'Save'); go.type = 'button';
      go.addEventListener('click', function () {
        var payload = { id: p.id || '', name: name.value.trim(), script: runtime === 'go' ? '' : script.value.trim(), args: args.value.trim() ? args.value.trim().split(/\s+/) : [], memory: parseInt(mem.value(), 10), enabled: on.value() === 'on' };
        go.disabled = true; msg.textContent = '';
        secured(function () { return api('POST', base, payload); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not save the process.'); }
          close(); J.toast('The process is saved.'); load();
        }).catch(function (err) { go.disabled = false; msg.textContent = err.message === 'Cancelled.' ? '' : err.message; });
      });
      body.appendChild(go);
    });
  }

  function control(p, op) {
    J.withCode(function () { return api('POST', base + '/' + p.id + '/' + op); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not ' + op + ' it.'); }
      J.toast(op === 'stop' ? 'Stopped.' : op === 'start' ? 'Started.' : 'Restarted.');
      setTimeout(load, 1200);
    }).catch(function (e) { if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
  }

  function showLog(p) {
    J.get(base + '/' + p.id + '/log?lines=200').then(function (j) {
      J.modal('Log of ' + p.name, function (body) {
        body.appendChild(el('pre', 'jj-logbox', (j && j.log && j.log.trim()) || (j && j.error ? 'The log could not be read.' : 'Nothing has been written yet.')));
      });
    });
  }

  function remove(p) {
    J.modal('Delete “' + p.name + '”?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The process is stopped and its service removed. The script stays in the site.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Delete process'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        secured(function () { return api('DELETE', base + '/' + p.id); }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not delete.'); }
          close(); J.toast('Deleted.'); load();
        }).catch(function (e) { go.disabled = false; if (e.message !== 'Cancelled.') { J.toast(e.message, true); } });
      });
      body.appendChild(go);
    });
  }

  var STATE = { active: ['on', 'Running'], activating: ['pull', 'Starting'], deactivating: ['pull', 'Stopping'], failed: ['off', 'Failed'], inactive: ['off', 'Stopped'], unknown: ['off', 'Unknown'] };
  function row(p) {
    var r = el('div', 'jj-taskrow');
    var name = el('div', 'jj-compname2');
    name.appendChild(el('strong', '', p.name));
    name.appendChild(el('small', '', what(p)));
    r.appendChild(name);
    r.appendChild(el('span', 'jj-taskwhen', (p.memory < 1024 ? p.memory + ' MB' : '1 GB') + (p.at_boot ? ' · at boot' : '')));
    var last = el('div', 'jj-tasklast');
    var st = STATE[p.state] || STATE.unknown;
    last.appendChild(el('span', 'jj-dstate jj-dstate-' + st[0], st[1]));
    var info = [];
    if (p.state === 'active' && p.uptime) { info.push('for ' + since(p.uptime)); }
    if (p.restarts) { info.push(p.restarts + (p.restarts === 1 ? ' restart' : ' restarts')); }
    if (info.length) { last.appendChild(el('small', '', info.join(' · '))); }
    r.appendChild(last);
    var acts = el('div', 'jj-compacts');
    var running = p.state === 'active' || p.state === 'activating';
    var tog = el('button', 'fm-btn fm-small', running ? 'Stop' : 'Start'); tog.type = 'button';
    tog.addEventListener('click', function () { control(p, running ? 'stop' : 'start'); });
    var log = el('button', 'fm-btn fm-small', 'Log'); log.type = 'button'; log.addEventListener('click', function () { showLog(p); });
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn'); more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + p.name); more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      J.menu(wrap, [{ label: 'Restart', run: function () { control(p, 'restart'); } }, { label: 'Change…', run: function () { form(p); } }, null, { label: 'Delete…', danger: true, run: function () { remove(p); } }]);
    });
    wrap.appendChild(more);
    acts.appendChild(tog); acts.appendChild(log); acts.appendChild(wrap);
    r.appendChild(acts);
    return r;
  }

  function draw() {
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', procs.length ? procs.length + (procs.length === 1 ? ' process' : ' processes') : 'No processes'));
    left.appendChild(el('div', 'jj-fwsub', 'Keep a worker or queue consumer of this site running. It runs as this site with ' + RUNS[runtime] + ', in its own sandbox, with a memory limit, and is started again when it fails. It cannot listen on the network.'));
    top.appendChild(left);
    var add = el('button', 'fm-btn fm-primary', 'Add process'); add.type = 'button'; add.addEventListener('click', function () { form(null); });
    add.disabled = procs.length >= max;
    top.appendChild(add);
    head.appendChild(top);
    box.appendChild(head);
    var runN = procs.filter(function (p) { return p.state === 'active' || p.state === 'activating'; }).length;
    var failN = procs.filter(function (p) { return p.state === 'failed'; }).length;
    var mem = procs.reduce(function (n, p) { return n + (p.memory || 0); }, 0);
    var rst = procs.reduce(function (n, p) { return n + (p.restarts || 0); }, 0);
    box.appendChild(J.tiles([
      { key: 'run', color: failN ? 'orange' : 'lime', label: 'Running', value: runN + ' / ' + procs.length, sub: failN ? failN + (failN === 1 ? ' has failed.' : ' have failed.') : (procs.length ? 'All as expected.' : 'Nothing is set up.') },
      { key: 'mem', color: 'purple', label: 'Memory limit', value: mem ? mem + ' MB' : '–', sub: 'Added up over all processes.' },
      { key: 'rst', color: 'yellow', label: 'Restarts', value: rst, sub: 'Since the processes last started.' },
      { key: 'slots', color: 'dark', label: 'Room left', value: Math.max(0, (max || 0) - procs.length), sub: 'Up to ' + (max || 0) + ' processes per site.' }
    ]));
    var card = el('section', 'jj-card jj-complist');
    if (!procs.length) { card.appendChild(el('div', 'jj-empty', 'Nothing runs in the background. Add a process, for example a queue worker.')); }
    else {
      var hd = el('div', 'jj-taskrow jj-thead');
      ['Process', 'Memory', 'State', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
      card.appendChild(hd);
      var list = el('div', 'jj-complistbody');
      procs.forEach(function (p) { list.appendChild(row(p)); });
      card.appendChild(list);
    }
    box.appendChild(card);
  }

  function load() {
    return J.get(base).then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', j.error === 403 ? 'Only operators and administrators can see the processes.' : 'Could not load the processes. Processes are for PHP sites and apps.')); return; }
      procs = j.processes || []; runtime = j.runtime || 'php'; max = j.max || 10;
      draw();
    });
  }
  load();
  timer = window.setInterval(function () { if (!document.hidden && !document.querySelector('dialog[open]')) { load(); } }, 15000);
})();
