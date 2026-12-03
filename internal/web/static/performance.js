// Performance of one website: php.ini settings from a fixed list, the Nginx
// page cache, the WordPress object cache in Redis, and how requests reach the
// code (the app preset). Every change asks for the authenticator code.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/performance$/.exec(window.location.pathname);
  var box = document.getElementById('performance');
  if (!m || !box) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  document.title = 'Josjis · ' + site;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var busy = false;

  function opts(list, fmt) { return list.map(function (v) { return { value: String(v), label: fmt ? fmt(v) : String(v) }; }); }
  function secs(n) {
    if (n % 86400 === 0) { return n / 86400 + (n === 86400 ? ' day' : ' days'); }
    if (n % 3600 === 0) { return n / 3600 + (n === 3600 ? ' hour' : ' hours'); }
    if (n % 60 === 0) { return n / 60 + (n === 60 ? ' minute' : ' minutes'); }
    return n + ' seconds';
  }
  var DEF = [{ value: 'default', label: 'Default' }];

  // The php.ini settings a site may change. Values are the only ones the agent accepts.
  var INI = [
    { key: 'display_errors', title: 'Show errors', help: 'Off keeps PHP errors out of the pages visitors see. Turn it on only while you look for a bug.', options: DEF.concat([{ value: 'off', label: 'Off' }, { value: 'on', label: 'On' }]) },
    { key: 'error_reporting', title: 'Errors reported', help: 'Production leaves out deprecation notices; All reports everything, which is useful while developing.', options: DEF.concat([{ value: 'production', label: 'Production' }, { value: 'all', label: 'All' }]) },
    { key: 'max_input_vars', num: true, title: 'Form fields per request', help: 'How many fields one form may send (max_input_vars). Large menus and page builders may need more than the default 1000.', options: DEF.concat(opts([1000, 3000, 5000, 10000, 20000, 50000, 100000])) },
    { key: 'max_input_time', num: true, title: 'Time to receive a request', help: 'How long PHP waits for an upload or form to arrive (max_input_time). Slow uploads of large files may need more.', options: DEF.concat(opts([30, 60, 120, 300, 600], secs)) },
    { key: 'session_gc_maxlifetime', num: true, title: 'Session lifetime', help: 'How long an idle PHP session is kept before it may be cleaned up (session.gc_maxlifetime).', options: DEF.concat(opts([1440, 3600, 28800, 86400, 604800], secs)) },
    { key: 'date_timezone', title: 'Time zone', help: 'The time zone PHP uses for dates (date.timezone). Default is UTC.', options: DEF },
    { key: 'opcache_enable', title: 'OPcache', help: 'Keeps compiled PHP in memory, which makes pages much faster. Turn it off only to debug code that does not seem to change. Its memory size is a server setting.', options: DEF.concat([{ value: 'on', label: 'On' }, { value: 'off', label: 'Off' }]) }
  ];

  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  // Runs fn while the button shows that it works; one change at a time.
  function working(btn, label, fn) {
    if (busy) { J.toast('Wait for the change that is running.'); return; }
    busy = true;
    var old = btn.textContent;
    btn.disabled = true; btn.textContent = label; btn.classList.add('jj-working');
    var done = function () { busy = false; btn.disabled = false; btn.textContent = old; btn.classList.remove('jj-working'); };
    Promise.resolve().then(fn).then(done, function (e) { done(); fail(e); });
  }
  // A change confirmed with the second factor.
  function secured(path, body) {
    return J.confirm2FA().then(function () {
      return J.withCode(function () { return J.post(path, body); });
    }).then(function (r) {
      if (r.status !== 200 && r.status !== 202) { throw new Error((r.data && r.data.error) || 'The change was not made.'); }
      return r.data || {};
    });
  }
  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(j.result || {}); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  // A row with a title, an explanation and a select.
  function pickRow(title, help, options, value) {
    if (!options.some(function (o) { return o.value === value; })) { options = options.concat([{ value: value, label: value }]); }
    var r = el('div', 'jj-act jj-protset');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', title));
    var sub = el('div', 'jj-act-sub', help);
    t.appendChild(sub);
    r.appendChild(t);
    var host = el('div', 'protpick jj-protpick');
    r.appendChild(host);
    var pick = J.select(host, { options: options, value: value, label: title });
    return { row: r, pick: pick, host: host, sub: sub, start: value };
  }
  function applyBar(text, label, onClick) {
    var bar = el('div', 'jj-applybar');
    bar.appendChild(el('span', 'jj-applyhint', text));
    var btn = el('button', 'fm-btn fm-primary', label);
    btn.type = 'button'; btn.disabled = true;
    btn.addEventListener('click', function () { onClick(btn); });
    bar.appendChild(btn);
    return { bar: bar, btn: btn };
  }
  function watch(rows, ab) {
    function dirty() {
      var changed = rows.some(function (x) { return x.pick.value() !== x.start; });
      ab.btn.disabled = !changed;
      ab.bar.classList.toggle('on', changed);
    }
    rows.forEach(function (x) { x.host.addEventListener('change', dirty); });
  }

  // ---- PHP settings -----------------------------------------------------------
  function iniCard(d) {
    var c = J.card('PHP settings', 'php.ini values for this site only');
    var cur = d.php_ini || {}, rows = [];
    INI.forEach(function (o) {
      var options = o.options;
      if (o.key === 'date_timezone') { options = DEF.concat((d.timezones || []).map(function (z) { return { value: z, label: z.replace(/_/g, ' ') }; })); }
      var v = cur[o.key] ? String(cur[o.key]) : 'default';
      var x = pickRow(o.title, o.help, options, v);
      x.key = o.key; x.num = o.num;
      rows.push(x);
      c.appendChild(x.row);
    });
    var ab = applyBar('Applies after you confirm with your authenticator code. PHP reloads; nothing else is touched.', 'Apply changes', function (btn) {
      var body = {};
      rows.forEach(function (x) {
        var v = x.pick.value();
        if (v === x.start) { return; }
        body[x.key] = x.num ? (v === 'default' ? 0 : parseInt(v, 10)) : v;
      });
      working(btn, 'Applying…', function () {
        return secured(base + '/phpini', body).then(function () { J.toast('The new PHP settings are in place.'); return load(); });
      });
    });
    watch(rows, ab);
    c.appendChild(ab.bar);
    return c;
  }

  // ---- App preset -------------------------------------------------------------
  function presetCard(d) {
    var c = J.card('App preset', 'How requests reach the code');
    var list = d.presets || [];
    var value = d.preset || 'plain';
    var help = function (id) { var p = list.filter(function (x) { return x.id === id; })[0]; return p ? p.help : ''; };
    var x = pickRow('Preset', help(value), list.map(function (p) { return { value: p.id, label: p.label }; }), value);
    x.host.addEventListener('change', function () { x.sub.textContent = help(x.pick.value()); });
    c.appendChild(x.row);
    if (d.kind === 'php') {
      c.appendChild(el('div', 'jj-perfnote', 'Laravel serves the public/ folder of your app: upload the whole app into this site’s files, so its public/ folder ends up at public/public. Certificate checks keep working with every preset.'));
    }
    var ab = applyBar('The web server configuration is checked before it is used.', 'Apply preset', function (btn) {
      working(btn, 'Applying…', function () {
        return secured(base + '/preset', { preset: x.pick.value() }).then(function () { J.toast('The preset is in place.'); return load(); });
      });
    });
    watch([x], ab);
    c.appendChild(ab.bar);
    return c;
  }

  // ---- Page cache -------------------------------------------------------------
  function cacheCard(d) {
    var c = J.card('Page cache', 'Nginx keeps finished pages');
    if (!d.cache_available) {
      var why = d.webserver ? 'This server uses ' + (d.webserver === 'apache' ? 'Apache' : d.webserver === 'caddy' ? 'Caddy' : d.webserver) + '. ' : '';
      c.appendChild(el('div', 'jj-empty', why + 'The page cache is available on Nginx only.'));
      return c;
    }
    var on = pickRow('Page cache', 'Pages are answered by Nginx without running PHP. Logged-in users, comments, carts, admin and login pages, POST requests and requests with credentials always go to PHP.', [{ value: 'off', label: 'Off' }, { value: 'on', label: 'On' }], d.page_cache ? 'on' : 'off');
    var ttl = pickRow('Keep pages for', 'A changed page can be seen this late, unless you empty the cache.', opts(d.cache_ttls || [600], secs), String(d.cache_ttl || 600));
    c.appendChild(on.row); c.appendChild(ttl.row);
    var purge = el('div', 'jj-act');
    var pt = el('div', 'jj-act-text');
    pt.appendChild(el('div', 'jj-act-title', 'Empty the cache'));
    pt.appendChild(el('div', 'jj-act-sub', 'Every page is fetched fresh from PHP next time. The response header X-Josjis-Cache says HIT, MISS or BYPASS.'));
    purge.appendChild(pt);
    var pb = el('button', 'fm-btn', 'Empty cache'); pb.type = 'button';
    pb.addEventListener('click', function () {
      working(pb, 'Emptying…', function () {
        return secured(base + '/cache/purge', {}).then(function () { J.toast('The page cache is empty.'); });
      });
    });
    purge.appendChild(pb);
    c.appendChild(purge);
    var ab = applyBar('Applies after you confirm with your authenticator code.', 'Apply changes', function (btn) {
      working(btn, 'Applying…', function () {
        return secured(base + '/cache', { enabled: on.pick.value() === 'on', ttl: parseInt(ttl.pick.value(), 10) }).then(function () {
          J.toast(on.pick.value() === 'on' ? 'The page cache is on.' : 'The page cache is off and empty.');
          return load();
        });
      });
    });
    watch([on, ttl], ab);
    c.appendChild(ab.bar);
    return c;
  }

  // ---- Object cache -----------------------------------------------------------
  function redisCard(d) {
    var c = J.card('Object cache', 'WordPress keeps database results in Redis');
    if (!d.wordpress) { c.appendChild(el('div', 'jj-empty', 'Only for WordPress sites.')); return c; }
    if (!d.redis_installed) {
      var e = el('div', 'jj-empty', 'Install Redis from Components first. ');
      var a = el('a', 'jj-link', 'Open Components'); a.href = '/components';
      e.appendChild(a);
      c.appendChild(e);
      return c;
    }
    if (d.readonly_code) { c.appendChild(el('div', 'jj-empty', 'The code of this site is read-only. Make it writable in Protection to change this.')); return c; }
    var x = pickRow('Redis object cache', 'Installs the Redis Object Cache plugin from wordpress.org and points it at this server’s Redis with a key prefix and a Redis user of its own: a random password in wp-config.php, and access to this site’s keys only. Sites without the object cache cannot log in to Redis at all. Sites still share Redis’s memory and CPU.', [{ value: 'off', label: 'Off' }, { value: 'on', label: 'On' }], d.redis_cache ? 'on' : 'off');
    c.appendChild(x.row);
    if (d.redis_access === 'open') {
      var w = el('div', 'jj-empty', 'Redis on this server still accepts connections without a login (installed before logins existed). Turning the cache on locks it down; so does this button. Redis restarts once, and applications that used it without a login lose access. ');
      var sb = el('button', 'fm-btn', 'Lock Redis down');
      sb.type = 'button';
      sb.addEventListener('click', function () {
        working(sb, 'Working…', function () {
          return secured('/api/v1/redis/secure', {}).then(function (r) {
            return r.job ? pollJob(r.job) : r;
          }).then(function () { J.toast('Redis is locked down.'); return load(); });
        });
      });
      w.appendChild(sb);
      c.appendChild(w);
    }
    var ab = applyBar('This can take a minute: the plugin is downloaded.', 'Apply', function (btn) {
      working(btn, 'Working…', function () {
        return secured(base + '/redis', { enabled: x.pick.value() === 'on' }).then(function (r) {
          return r.job ? pollJob(r.job) : r;
        }).then(function () { J.toast(x.pick.value() === 'on' ? 'The object cache is on.' : 'The object cache is off.'); return load(); });
      });
    });
    watch([x], ab);
    c.appendChild(ab.bar);
    instanceSection(c, d);
    return c;
  }

  // ---- Own Redis server -------------------------------------------------------
  // Opt-in: the object cache runs in a Redis server of its own, so a runaway
  // script blocks only this site. Shown only while the cache is on; the
  // status comes from an admin-only call, so for others nothing is drawn.
  function instanceSection(c, d) {
    if (!d.redis_cache) { return; }
    var holder = el('div', 'jj-col');
    c.appendChild(holder);
    J.get(base + '/redis/instance').then(function (r) {
      if (!r || r.error) { return; }
      var it = (r.instances || [])[0], plan = r.plan || {};
      var line;
      if (it) {
        line = it.responding ? 'Running' + (it.used_memory_mb !== undefined ? ', using ' + it.used_memory_mb + ' MB of its ' + it.memory_mb + ' MB' : '') + '.' : (it.busy ? 'Blocked by a script; the panel frees it within a minute.' : 'Not answering (' + (it.active || 'unknown') + ').');
      }
      var cur = d.redis_instance ? 'instance' : 'shared';
      var sizes = [16, 32, 64, 128, 256, 512].filter(function (n) { return n >= (plan.min_mb || 16) && n <= (plan.max_mb || 16); });
      if (!sizes.length) { sizes = [plan.min_mb || 16]; }
      var memVal = String(plan.memory_mb || sizes[0]);
      var kind = pickRow('Redis server', 'Shared: one Redis for all sites, each limited to its own keys; an endless Lua script of one site can block the others until the panel kills it. Own server: a Redis service just for this site, on a socket only this site can reach, with its own memory cap; a runaway script blocks only this site.' + (line ? ' ' + line : ''), [{ value: 'shared', label: 'Shared' }, { value: 'instance', label: 'Own server' }], cur);
      var mem = pickRow('Memory of the own server', 'The most the cache may hold (maxmemory, least recently used keys go first). The server takes this plus about 8 MB when full.', sizes.map(function (n) { return { value: String(n), label: n + ' MB' }; }), memVal);
      var force = pickRow('If the memory check fails', 'The check counts the installed components and the other servers against this server’s memory.', [{ value: 'stop', label: 'Do not create it' }, { value: 'force', label: 'Create it anyway' }], 'stop');
      holder.appendChild(kind.row);
      var warn = plan.warning ? el('div', 'jj-perfnote', 'Note: ' + plan.warning + '.') : null;
      function show() {
        var creating = kind.pick.value() === 'instance' && cur === 'shared';
        mem.row.style.display = creating ? '' : 'none';
        force.row.style.display = creating && plan.fits === false ? '' : 'none';
        if (warn) { warn.style.display = creating ? '' : 'none'; }
      }
      holder.appendChild(mem.row);
      holder.appendChild(force.row);
      if (warn) { holder.appendChild(warn); }
      kind.host.addEventListener('change', show);
      show();
      var ab = applyBar('Starts or removes the service and changes wp-config.php. The cache starts empty.', 'Apply', function (btn) {
        var on = kind.pick.value() === 'instance';
        var body = on ? { enabled: true, memory_mb: parseInt(mem.pick.value(), 10), force: force.pick.value() === 'force' } : { enabled: false };
        working(btn, 'Working…', function () {
          return secured(base + '/redis/instance', body).then(function (res) {
            return res.job ? pollJob(res.job) : res;
          }).then(function () { J.toast(on ? 'The site has its own Redis server.' : 'The site uses the shared Redis again.'); return load(); });
        });
      });
      watch([kind], ab);
      holder.appendChild(ab.bar);
    });
  }

  function draw(d) {
    box.textContent = '';
    if (d.kind !== 'php' && d.kind !== 'static') {
      box.appendChild(el('div', 'jj-empty', 'There is nothing to tune here for this kind of site.'));
      return;
    }
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    if (d.kind === 'php') {
      var ini = Object.keys(d.php_ini || {}).filter(function (k) { return (d.php_ini || {})[k] !== undefined && (d.php_ini || {})[k] !== ''; }).length;
      box.appendChild(J.tiles([
        { key: 'cache', color: d.page_cache ? 'lime' : 'dark', label: 'Page cache', value: !d.cache_available ? 'N/A' : (d.page_cache ? 'On' : 'Off'), sub: !d.cache_available ? 'Nginx only.' : (d.page_cache ? 'Nginx answers without PHP.' : 'Every page runs PHP.') },
        { key: 'redis', color: 'purple', label: 'Object cache', value: !d.redis_installed ? 'N/A' : (d.redis_cache ? 'On' : 'Off'), sub: !d.redis_installed ? 'Redis is not installed.' : (d.redis_instance ? 'A Redis server of its own.' : (d.redis_access === 'open' ? 'Redis accepts anonymous clients.' : 'Redis, with a login of its own.')) },
        { key: 'ini', color: 'yellow', label: 'PHP settings', value: ini, sub: ini ? 'Changed from the default.' : 'All at their defaults.' },
        { key: 'preset', color: 'dark', label: 'Request path', value: String(d.preset || 'plain'), sub: 'How requests reach the site.' }
      ]));
      left.appendChild(iniCard(d));
      right.appendChild(cacheCard(d));
      right.appendChild(redisCard(d));
    }
    (d.kind === 'php' ? left : right).appendChild(presetCard(d));
    box.appendChild(left); box.appendChild(right);
  }

  function skeleton() {
    function line(w) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', '16px'); return d; }
    function sk(title, n) {
      var c = J.card(title);
      for (var i = 0; i < n; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('55%')); r.appendChild(line('20%')); c.appendChild(r); }
      return c;
    }
    box.textContent = '';
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    left.appendChild(sk('PHP settings', 5));
    right.appendChild(sk('Page cache', 2)); right.appendChild(sk('App preset', 1));
    box.appendChild(left); box.appendChild(right);
  }

  function load() {
    return J.get(base + '/perf').then(function (d) {
      if (!d) { return; }
      if (d.error) {
        box.textContent = '';
        box.appendChild(el('div', 'jj-empty', d.error === 404 || d.error === 400 ? 'There is no website called ' + site + '.' : 'Could not load the settings. Is the agent running?'));
        return;
      }
      draw(d);
    });
  }

  skeleton();
  load();
})();
