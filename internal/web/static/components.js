// Components: what can be installed on this server, what is, and what it costs in memory.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('comp');
  if (!box) { return; }
  var KIND = { webserver: 'Web server', runtime: 'Runtime', database: 'Database', tool: 'Tool' };
  var GROUPS = [['webserver', 'Web servers'], ['runtime', 'Runtimes'], ['database', 'Databases'], ['tool', 'Tools']];
  var TUNABLE = { mariadb: 1, postgresql: 1, redis: 1, mongodb: 1 };
  var REPO = { sury: 'The Sury repository', mongodb: 'MongoDB’s repository' };
  var all = [], repos = {}, server = null, filter = 'all', query = '', working = null;
  var gridHost = null, summaryHost = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  // ---- Work ------------------------------------------------------------------
  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  function run(c, verb, force) {
    if (working) { J.toast('Wait for ' + working.name + ' to finish first.'); return; }
    J.confirm2FA().then(function () {
      working = { name: c.name, id: c.id, verb: verb };
      drawGrid();
      return J.withCode(function () { return J.post('/api/v1/components/' + encodeURIComponent(c.id) + '/' + verb, force ? { force: true } : undefined); });
    }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the task.'); }
      return pollJob(r.data.job);
    }).then(function () {
      working = null;
      J.toast(c.name + (verb === 'install' ? ' is installed.' : ' is removed.'));
      return load();
    }).catch(function (e) {
      working = null; drawGrid();
      if (e.message === 'Cancelled.') { return; }
      failure(c, verb, e.message);
      load();
    });
  }

  // Third-party repositories: Sury (PHP versions the distribution does not
  // ship) and MongoDB's own (the only source of MongoDB).
  function repoTask(repo, verb, then) {
    if (working) { J.toast('Wait for ' + working.name + ' to finish first.'); return; }
    J.confirm2FA().then(function () {
      working = { name: 'the repository', id: repo, verb: verb };
      drawGrid();
      return J.withCode(function () { return J.post('/api/v1/repos/' + repo + '/' + verb); });
    }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the task.'); }
      return pollJob(r.data.job);
    }).then(function () {
      working = null;
      J.toast(REPO[repo] + (verb === 'enable' ? ' is added.' : ' is removed.'));
      return load().then(function () { if (then) { then(); } });
    }).catch(function (e) {
      working = null; drawGrid();
      if (e.message !== 'Cancelled.') { J.modal('The repository task failed', function (body) { body.appendChild(el('p', 'jj-dtext', e.message)); }); }
    });
  }

  function suryDialog(c) {
    J.modal('Add the Sury repository?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', c.name + ' is not in this system’s own repositories. Several PHP versions side by side come from the Sury repository (packages.sury.org), run by Ondřej Surý, a PHP maintainer of Debian. It is a third party: its packages are not checked by your distribution.'));
      body.appendChild(el('p', 'jj-dtext', 'Josjis adds it with its signing key built into the program, trusts that key for this one source only, and gives it a low priority, so it is used only for packages your distribution does not have. One thing changes: the shared php-common package has to come from Sury, and with it the PHP packages already installed (and a few libraries such as PCRE and GD) may be replaced by Sury’s builds of the same version when apt upgrades them. The default PHP version number stays the same. You can remove the repository again here.'));
      var go = el('button', 'fm-btn jj-addgo fm-primary', 'Add the repository and install');
      go.type = 'button';
      go.addEventListener('click', function () { close(); repoTask('sury', 'enable', function () { run(c, 'install'); }); });
      body.appendChild(go);
    });
  }

  function mongoDialog(c) {
    J.modal('Add MongoDB’s repository?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'MongoDB is not packaged by Debian or Ubuntu. It comes from MongoDB’s own repository (repo.mongodb.org), run by MongoDB, Inc. It is a third party: its packages are not checked by your distribution.'));
      body.appendChild(el('p', 'jj-dtext', 'Josjis adds it for MongoDB 9.0 with MongoDB’s signing key built into the program (fingerprint B3B4 2B6C 39E5 CDDE C0A2 7E3C F366 D55B 602E 502D), trusts that key for this one source only, and gives it a low priority, so it never replaces a package of your system. MongoDB is heavy: it needs about 450 MB of memory on a small server, more on a large one. It is set up to listen on this server only, with a login always required. You can remove the repository again here.'));
      var go = el('button', 'fm-btn jj-addgo fm-primary', 'Add the repository and install');
      go.type = 'button';
      go.addEventListener('click', function () { close(); repoTask('mongodb', 'enable', function () { run(c, 'install'); }); });
      body.appendChild(go);
    });
  }

  function failure(c, verb, msg) {
    if (verb === 'install' && /Sury repository first/.test(msg)) { suryDialog(c); return; }
    if (verb === 'install' && /MongoDB repository first/.test(msg)) { mongoDialog(c); return; }
    J.modal((verb === 'install' ? 'Could not install ' : 'Could not remove ') + c.name, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', msg));
      if (verb === 'install' && /^not enough memory/.test(msg)) {
        var any = el('button', 'fm-btn jj-addgo fm-primary', 'Install anyway');
        any.type = 'button';
        any.addEventListener('click', function () { close(); run(c, verb, true); });
        body.appendChild(any);
      }
    });
  }

  // PHP extensions: a fixed list per installed PHP version.
  function extDialog(c) {
    var ver = c.id.slice(3);
    J.modal(c.name + ' extensions', function (body) {
      body.appendChild(el('p', 'jj-dtext', 'Extras that some sites and plugins ask for. They come from your distribution’s repositories (or Sury, when it is added). The usual ones for WordPress are already included.'));
      var list = el('div', 'jj-extlist');
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert');
      body.appendChild(list); body.appendChild(msg);
      var busy = false;
      function draw(exts) {
        list.textContent = '';
        exts.forEach(function (x) {
          var r = el('div', 'jj-act jj-extrow');
          var t = el('div', 'jj-act-text');
          t.appendChild(el('div', 'jj-act-title', x.label));
          t.appendChild(el('div', 'jj-act-sub', x.desc + (!x.installed && !x.available ? ' · not offered by this system’s repositories' : '')));
          r.appendChild(t);
          var b = el('button', 'fm-btn fm-small' + (x.installed ? '' : ' fm-primary'), x.installed ? 'Remove' : 'Install');
          b.type = 'button'; b.disabled = busy || (!x.installed && !x.available);
          b.addEventListener('click', function () { change(x); });
          r.appendChild(b);
          list.appendChild(r);
        });
      }
      function load() {
        return J.get('/api/v1/php/' + ver + '/extensions').then(function (j) {
          if (!j || j.error) { msg.textContent = 'Could not read the extensions.'; return; }
          draw(j.extensions || []);
        });
      }
      function change(x) {
        if (busy || working) { return; }
        var verb = x.installed ? 'remove' : 'install';
        msg.textContent = '';
        (x.installed
          ? J.ask({ title: 'Remove the ' + x.label + ' extension?', text: 'Sites and plugins that use it can stop working until it is installed again.', confirm: 'Remove extension', danger: true })
          : Promise.resolve(true)).then(function (ok) { if (!ok) { throw new Error('Cancelled.'); } return J.confirm2FA(); }).then(function () {
          busy = true; msg.textContent = (verb === 'install' ? 'Installing ' : 'Removing ') + x.label + '…';
          Array.prototype.forEach.call(list.querySelectorAll('button'), function (b) { b.disabled = true; });
          return J.withCode(function () { return J.post('/api/v1/php/' + ver + '/extensions/' + x.id + '/' + verb); });
        }).then(function (r) {
          if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the task.'); }
          return pollJob(r.data.job);
        }).then(function () {
          busy = false; msg.textContent = '';
          J.toast(x.label + (verb === 'install' ? ' is installed.' : ' is removed.'));
          return load();
        }).catch(function (e) {
          busy = false;
          msg.textContent = e.message === 'Cancelled.' ? '' : e.message;
          return load();
        });
      }
      load();
    });
  }

  function confirmRemove(c) {
    // A web server or a database takes the sites that use it down: the name must be typed.
    var big = c.kind === 'webserver' || c.kind === 'database';
    J.ask({
      title: 'Remove ' + c.name + '?',
      text: 'The package is removed. Its configuration and data are kept, so installing it again brings everything back.' + (big ? ' Sites that use it stop working until then.' : ''),
      confirm: 'Remove ' + c.name, danger: true, type: big ? c.name : undefined
    }).then(function (ok) { if (ok) { run(c, 'remove'); } });
  }

  // Settings: what this server's size recommends for a database, whether it is in
  // place, and a button to apply it (it needs a fresh code, like every change).
  function settings(c) {
    J.get('/api/v1/tuning').then(function (t) {
      var target = t && !t.error ? (t.targets || []).filter(function (x) { return x.component === c.id; })[0] : null;
      J.modal(c.name + ' settings', function (body, close) {
        if (!target) { body.appendChild(el('p', 'jj-dtext', t && t.error ? 'Could not read the recommended settings.' : 'No settings are managed for this component.')); return; }
        body.appendChild(el('p', 'jj-dtext', 'Sized for this server: ' + t.ram_mb + ' MB of memory and ' + t.cpus + ' CPU' + (t.cpus === 1 ? '' : 's') + ' (profile: ' + t.profile + ').'));
        var state = el('div', 'jj-compstate ' + (target.changed ? 'warn' : 'ok'), target.changed ? 'The recommended settings are not in place yet.' : 'The recommended settings are in place.');
        body.appendChild(state);
        var lines = (target.desired || '').split('\n').filter(function (l) { return l && l.charAt(0) !== '#'; });
        body.appendChild(el('div', 'jj-compfile', target.path || ''));
        body.appendChild(el('pre', 'jj-logbox', lines.join('\n') || '(nothing)'));
        if (target.changed) {
          var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
          var go = el('button', 'fm-btn fm-primary jj-addgo', 'Apply recommended');
          go.type = 'button';
          body.appendChild(el('p', 'jj-fhint', 'Applying restarts ' + c.name + ' for a moment.'));
          go.addEventListener('click', function () {
            go.disabled = true; msg.textContent = '';
            J.withCode(function () { return J.post('/api/v1/tuning/' + encodeURIComponent(c.id) + '/apply'); }).then(function (a) {
              if (a.status !== 200) { throw new Error(a.data.error || 'It could not be applied.'); }
              close(); J.toast(c.name + ' now uses the recommended settings.');
            }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
          });
          body.appendChild(go);
        }
      });
    });
  }

  // ---- Page ------------------------------------------------------------------
  function summary() {
    var installed = all.filter(function (c) { return c.installed; });
    var ram = installed.reduce(function (n, c) { return n + c.ram_mb; }, 0);
    summaryHost.textContent = '';
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', installed.length + (installed.length === 1 ? ' component installed' : ' components installed')));
    var extra = [];
    if (repos.sury) { extra.push('for extra PHP versions, the Sury repository'); }
    if (repos.mongodb) { extra.push('for MongoDB, MongoDB’s repository'); }
    left.appendChild(el('div', 'jj-fwsub', (extra.length ? 'Packages come from your distribution’s own repositories and, ' + extra.join('; ') + ', checked by apt. ' : 'Packages come from your distribution’s own repositories, checked by apt. ') + 'Removing keeps configuration and data.'));
    top.appendChild(left);
    if (server && server.ram_mb) {
      var mem = el('div', 'jj-compmem');
      mem.appendChild(el('div', 'jj-compmemtext', '~' + ram + ' MB of ' + server.ram_mb + ' MB'));
      var bar = el('div', 'jj-membar');
      var fill = el('div', 'jj-memfill');
      fill.style.setProperty('width', Math.min(100, Math.round(100 * ram / server.ram_mb)) + '%');
      bar.appendChild(fill);
      mem.appendChild(bar);
      mem.appendChild(el('div', 'jj-compmemsub', 'memory the installed components use when running'));
      top.appendChild(mem);
    }
    summaryHost.appendChild(top);
    [['sury', 'The Sury repository (third party) is added, for PHP versions the distribution does not ship. '],
      ['mongodb', 'MongoDB’s repository (third party) is added, for MongoDB. ']].forEach(function (x) {
      if (!repos[x[0]]) { return; }
      var rr = el('div', 'jj-fwsub jj-reporow');
      rr.appendChild(document.createTextNode(x[1]));
      var rb = el('button', 'fm-btn fm-small', 'Remove the repository');
      rb.type = 'button'; rb.disabled = !!working;
      rb.addEventListener('click', function () { repoTask(x[0], 'disable'); });
      rr.appendChild(rb);
      summaryHost.appendChild(rr);
    });
  }

  function matches(c) {
    if (filter === 'installed' && !c.installed) { return false; }
    if (filter === 'available' && c.installed) { return false; }
    if (!query) { return true; }
    return (c.name + ' ' + (c.desc || '') + ' ' + (KIND[c.kind] || '')).toLowerCase().indexOf(query) >= 0;
  }

  function rowFor(c) {
    var isWorking = working && working.id === c.id;
    var r = el('div', 'jj-comprow' + (isWorking ? ' busy' : ''));
    var name = el('div', 'jj-compname2');
    name.appendChild(el('strong', '', c.name));
    name.appendChild(el('small', '', c.desc || (KIND[c.kind] || '')));
    r.appendChild(name);
    var kind = el('div', 'jj-compkind');
    kind.appendChild(el('span', 'jj-wpchip', KIND[c.kind] || c.kind));
    r.appendChild(kind);
    var mem = el('div', 'jj-compmem2');
    mem.appendChild(el('span', '', c.ram_mb ? '~' + c.ram_mb + ' MB' : '–'));
    if (c.version) { mem.appendChild(el('small', 'jj-compver', c.version)); }
    r.appendChild(mem);
    var st = el('span', 'jj-dstate jj-dstate-' + (isWorking ? 'pull' : c.installed ? 'on' : 'off'),
      isWorking ? (working.verb === 'install' ? 'Installing' : 'Removing') : c.installed ? 'Installed' : 'Not installed');
    var sc = el('div', 'jj-compstatus');
    sc.appendChild(st);
    r.appendChild(sc);
    var acts = el('div', 'jj-compacts');
    if (c.installed && TUNABLE[c.id]) {
      var s = el('button', 'fm-btn fm-small', 'Settings');
      s.type = 'button';
      s.addEventListener('click', function () { settings(c); });
      acts.appendChild(s);
    }
    if (c.installed && /^php\d\.\d$/.test(c.id)) {
      var ex = el('button', 'fm-btn fm-small', 'Extensions');
      ex.type = 'button';
      ex.addEventListener('click', function () { extDialog(c); });
      acts.appendChild(ex);
    }
    var b = el('button', 'fm-btn fm-small' + (c.installed ? '' : ' fm-primary'), c.installed ? 'Remove' : 'Install');
    b.type = 'button'; b.disabled = !!working;
    b.addEventListener('click', function () { if (c.installed) { confirmRemove(c); } else { run(c, 'install'); } });
    acts.appendChild(b);
    r.appendChild(acts);
    return r;
  }

  function drawGrid() {
    // Installed first, then web servers, runtimes, databases and tools.
    var order = { webserver: 0, runtime: 1, database: 2, tool: 3 };
    var items = all.filter(matches).sort(function (a, b) {
      return (b.installed ? 1 : 0) - (a.installed ? 1 : 0) || (order[a.kind] - order[b.kind]) || a.name.localeCompare(b.name);
    });
    gridHost._jjFirst = Math.min(gridHost._jjFirst || 0, Math.max(0, items.length - 1));
    gridHost.textContent = '';
    if (!items.length) {
      if (gridHost._jjPager) { gridHost._jjPager.hidden = true; }
      gridHost.appendChild(el('div', 'jj-empty', 'Nothing matches.'));
    } else {
      J.paginate(gridHost, items, rowFor, { size: 10 });
    }
    if (summaryHost) { summary(); }
  }

  function toolbar() {
    var bar = el('div', 'jj-permbar jj-comptools');
    var search = el('input', 'field jj-permsearch');
    search.type = 'search'; search.placeholder = 'Search components'; search.autocomplete = 'off'; search.spellcheck = false;
    search.addEventListener('input', function () { query = search.value.trim().toLowerCase(); gridHost._jjFirst = 0; drawGrid(); });
    bar.appendChild(search);
    var tabs = el('div', 'jj-permfilters');
    [['all', 'All'], ['installed', 'Installed'], ['available', 'Not installed']].forEach(function (f) {
      var b = el('button', 'jj-permfilter' + (f[0] === filter ? ' on' : ''), f[1]);
      b.type = 'button';
      b.addEventListener('click', function () {
        filter = f[0];
        Array.prototype.forEach.call(tabs.children, function (x) { x.classList.toggle('on', x === b); });
        gridHost._jjFirst = 0;
        drawGrid();
      });
      tabs.appendChild(b);
    });
    bar.appendChild(tabs);
    return bar;
  }

  function build() {
    box.textContent = '';
    summaryHost = el('section', 'jj-card jj-wphead');
    box.appendChild(summaryHost);
    box.appendChild(toolbar());
    var list = el('section', 'jj-card jj-complist');
    var hd = el('div', 'jj-comprow jj-thead');
    ['Component', 'Type', 'Memory', 'Status', ''].forEach(function (x) { hd.appendChild(el('span', 'jj-tcell', x)); });
    list.appendChild(hd);
    gridHost = el('div', 'jj-complistbody');
    list.appendChild(gridHost);
    box.appendChild(list);
    drawGrid();
  }

  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '16px'); return d; }
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    head.appendChild(line('280px', '34px')); head.appendChild(line('420px', '14px'));
    box.appendChild(head);
    var list = el('section', 'jj-card jj-complist');
    for (var i = 0; i < 6; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('45%')); r.appendChild(line('16%')); list.appendChild(r); }
    box.appendChild(list);
  }

  function load() {
    return Promise.all([J.get('/api/v1/components'), J.get('/api/v1/tuning')]).then(function (a) {
      var j = a[0];
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', 'Could not load components. Is the agent running?')); return; }
      all = j.components || [];
      repos = j.repos || {};
      server = a[1] && !a[1].error ? a[1] : null;
      if (!gridHost || !gridHost.isConnected) { build(); } else { drawGrid(); }
    });
  }

  skeleton();
  load();
})();
