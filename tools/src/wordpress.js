// A WordPress site's page: its state, one-click login, plugins, themes,
// settings and users. Everything goes through the panel's WP-CLI actions.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/wordpress$/.exec(window.location.pathname);
  var box = document.getElementById('wp');
  if (!m || !box) { return; }
  var domain = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(domain);
  document.title = 'Josjis · ' + domain;

  var S = { info: null, users: [], plugins: [], themes: [], core: null, server: '', tls: false, readonly: false, stagingOf: '' };
  var X_ICON = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
  var MORE_ICON = '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
  function el(tag, cls, text) { return J.el(tag, cls, text); }

  // ---- Helpers ----------------------------------------------------------------
  function card(title, hint) {
    var c = el('section', 'jj-card');
    var h = el('div', 'jj-card-head');
    h.appendChild(el('h2', 'd jj-card-title', title));
    if (hint) { h.appendChild(el('span', 'jj-card-hint', hint)); }
    c.appendChild(h);
    return c;
  }
  function btn(label, cls, fn) {
    var b = el('button', cls, label);
    b.type = 'button';
    b.addEventListener('click', fn);
    return b;
  }
  function siteURL() { return ((S.server === 'caddy' || S.tls) ? 'https://' : 'http://') + domain; }

  function modal(title, build) {
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask jj-dbmodal';
    var body = el('div');
    body.appendChild(el('h2', 'd jj-dtitle', title));
    var x = el('button', 'jj-dclose');
    x.type = 'button'; x.setAttribute('aria-label', 'Close'); x.innerHTML = X_ICON;
    x.addEventListener('click', function () { dlg.close(); });
    build(body, function () { dlg.close(); });
    dlg.appendChild(x); dlg.appendChild(body);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    document.body.appendChild(dlg);
    dlg.showModal();
  }

  var taskEl = null;
  function working(text) {
    if (!taskEl) { return; }
    taskEl.textContent = text || '';
    taskEl.hidden = !text;
  }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(j.result); } else { reject(new Error((j && j.error) || 'It did not finish.')); }
        });
      })();
    });
  }

  // A backup of the site's files and database before anything is updated, unless it is switched off.
  var SNAP_KEY = 'jj-wp-snap-' + domain;
  function snapOn() { try { return window.localStorage.getItem(SNAP_KEY) !== 'off'; } catch (e) { return true; } }
  function snapSet(on) { try { window.localStorage.setItem(SNAP_KEY, on ? 'on' : 'off'); } catch (e) { /* the choice just is not kept */ } }
  function snapshot() {
    if (!snapOn()) { return Promise.resolve(); }
    working('Backing up the site first…');
    return J.withCode(function () { return J.post(base + '/wp/snapshot', {}); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the backup.'); }
      return pollJob(r.data.job);
    }).catch(function (e) {
      if (e.message === 'Cancelled.') { throw e; }
      throw new Error('The backup failed, so nothing was updated: ' + e.message);
    });
  }

  // One change to the site. Downloads run as a task; the rest answer at once.
  function change(body, busy) {
    var updating = /-update(-all)?$/.test(body.op);
    // The code is asked for first, so the status line only shows once work is under way.
    return J.confirm2FA().then(function () { return updating ? snapshot() : undefined; }).then(function () {
      working(busy || 'Working…');
      return J.withCode(function () { return J.post(base + '/wp/change', body); });
    }).then(function (r) {
      if (r.status === 202) { return pollJob(r.data.job); }
      if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
      return r.data;
    }).then(function (v) { working(''); return v; }, function (e) { working(''); throw e; });
  }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  // ---- Summary ---------------------------------------------------------------
  function chip(text, cls) { return el('span', 'jj-wpchip' + (cls ? ' ' + cls : ''), text); }

  function admins() { return S.users.filter(function (u) { return (u.roles || '').indexOf('administrator') >= 0; }); }

  function loginAs(user) {
    // The tab opens only once the code has been accepted and the link is ready,
    // so it never sits blank behind the code dialog.
    J.withCode(function () { return J.post(base + '/wp/login', { user_id: user.ID }); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not prepare the login.'); }
      var url = siteURL() + '/?josjis_login=' + encodeURIComponent(r.data.token);
      var tab = window.open(url, '_blank');
      if (tab) { tab.opener = null; return; }
      // The browser held the tab back: offer the link as a click.
      modal('Open WordPress', function (body, close) {
        body.appendChild(el('p', 'jj-dtext', 'Your browser blocked the new tab. This link logs in once and stops working in two minutes.'));
        var a = el('a', 'fm-btn fm-primary jj-addgo', 'Open ' + domain);
        a.href = url; a.target = '_blank'; a.rel = 'noopener noreferrer';
        a.addEventListener('click', function () { setTimeout(close, 0); });
        body.appendChild(a);
      });
    }).catch(fail);
  }
  function loginMenu(anchor) {
    var list = admins();
    if (!list.length) { J.toast('This site has no administrator to log in as.', true); return; }
    if (list.length === 1) { loginAs(list[0]); return; }
    var wrap = anchor.parentNode;
    J.menu(wrap, list.map(function (u) { return { label: u.user_login, run: function () { loginAs(u); } }; }));
  }

  function summary() {
    var c = el('section', 'jj-card jj-wphead');
    var i = S.info || {};
    var top = el('div', 'jj-wptop');
    var left = el('div', 'jj-wptitle');
    left.appendChild(el('h2', 'd jj-wpname', i.title || domain));
    var a = el('a', 'jj-wpurl', siteURL() + '/');
    a.href = siteURL() + '/'; a.target = '_blank'; a.rel = 'noopener noreferrer';
    left.appendChild(a);
    top.appendChild(left);
    var acts = el('div', 'jj-wpacts');
    var wrap = el('span', 'fm-morewrap');
    var login = btn('Log in to WordPress', 'fm-btn fm-primary jj-bigbtn', function () { loginMenu(login); });
    wrap.appendChild(login);
    acts.appendChild(btn('Clone…', 'fm-btn jj-bigbtn jj-wpclone', cloneDialog));
    if (S.stagingOf) { acts.appendChild(btn('Push to ' + S.stagingOf + '…', 'fm-btn jj-bigbtn jj-wppush', pushDialog)); }
    acts.appendChild(wrap);
    top.appendChild(acts);
    c.appendChild(top);

    var chips = el('div', 'jj-wpchips');
    chips.appendChild(chip('WordPress ' + (i.version || '?')));
    if (S.core && S.core.length) {
      var up = chip('Version ' + S.core[0].version + ' is available', 'jj-wpchip-up');
      chips.appendChild(up);
    }
    chips.appendChild(chip('PHP ' + (i.php || '?').split('-')[0]));
    if (i.theme) { chips.appendChild(chip('Theme: ' + i.theme)); }
    if (i.maintenance) { chips.appendChild(chip('Maintenance mode is on', 'jj-wpchip-warn')); }
    if (i.indexing === false) { chips.appendChild(chip('Hidden from search engines', 'jj-wpchip-warn')); }
    left.appendChild(chips);
    if (S.core && S.core.length) {
      var row = el('div', 'jj-wpupdate');
      row.appendChild(el('span', '', 'A newer WordPress is ready.'));
      row.appendChild(btn('Update WordPress', 'fm-btn fm-small', updateCore));
      c.appendChild(row);
    }
    taskEl = el('div', 'jj-wptask', '');
    taskEl.hidden = true;
    c.appendChild(taskEl);
    return c;
  }

  function updateCore() {
    J.ask({ title: 'Update WordPress core?', text: 'Your content is kept.' + (snapOn() ? ' The site is backed up first.' : ' Backing up first is switched off.'), confirm: 'Update now', danger: !snapOn() }).then(function (ok) {
      if (!ok) { throw new Error('Cancelled.'); }
      return J.confirm2FA();
    }).then(snapshot).then(function () {
      working('Updating WordPress…');
      return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(domain) + '/wordpress/update', {}); });
    }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the update.'); }
      return pollJob(r.data.job);
    }).then(function () { J.toast('WordPress was updated.'); working(''); return refresh(); }).catch(function (e) { working(''); fail(e); });
  }

  // ---- Settings --------------------------------------------------------------
  function toggleRow(title, text, on, op, flip) {
    var r = el('div', 'jj-act');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', title));
    t.appendChild(el('div', 'jj-act-sub', text));
    r.appendChild(t);
    var sw = el('button', 'jj-switch' + (on ? ' on' : ''));
    sw.type = 'button'; sw.setAttribute('role', 'switch'); sw.setAttribute('aria-checked', on ? 'true' : 'false'); sw.setAttribute('aria-label', title);
    sw.appendChild(el('span', 'jj-knob'));
    sw.addEventListener('click', function () {
      sw.disabled = true;
      change({ op: op, on: flip ? !on : !on }, 'Saving…').then(function () { return refresh(); }).catch(function (e) { sw.disabled = false; fail(e); });
    });
    r.appendChild(sw);
    return r;
  }
  function snapRow() {
    var r = el('div', 'jj-act');
    var tx = el('div', 'jj-act-text');
    tx.appendChild(el('div', 'jj-act-title', 'Back up before updating'));
    tx.appendChild(el('div', 'jj-act-sub', 'Saves the files and the database as encrypted backups before any update, and stops if that fails.'));
    r.appendChild(tx);
    var on = snapOn();
    var sw = el('button', 'jj-switch' + (on ? ' on' : ''));
    sw.type = 'button'; sw.setAttribute('role', 'switch'); sw.setAttribute('aria-checked', on ? 'true' : 'false'); sw.setAttribute('aria-label', 'Back up before updating');
    sw.appendChild(el('span', 'jj-knob'));
    sw.addEventListener('click', function () {
      on = !on; snapSet(on);
      sw.classList.toggle('on', on); sw.setAttribute('aria-checked', on ? 'true' : 'false');
    });
    r.appendChild(sw);
    return r;
  }
  function settings() {
    var c = card('Settings');
    var i = S.info || {};
    c.appendChild(toggleRow('Maintenance mode', 'Visitors see a short “back soon” page while you work. You can still log in.', !!i.maintenance, 'setting-maintenance'));
    c.appendChild(toggleRow('Visible to search engines', 'Off asks Google and others not to list the site. Good for a site that is not ready yet.', i.indexing !== false, 'setting-indexing'));
    c.appendChild(snapRow());
    return c;
  }

  // ---- Plugins and themes ----------------------------------------------------
  function listCard(kind, items, title) {
    var c = card(title, items.length + ' installed');
    var tools = el('div', 'jj-wptools');
    var outdated = items.filter(function (x) { return x.update === 'available'; });
    if (outdated.length) {
      tools.appendChild(btn('Update all (' + outdated.length + ')', 'fm-btn fm-small', function () {
        change({ op: kind + '-update-all' }, 'Updating ' + kind + 's…').then(function () { J.toast('Updated.'); return refresh(); }).catch(fail);
      }));
    }
    tools.appendChild(btn('Add ' + kind, 'fm-btn fm-small', function () { addDialog(kind); }));
    // The buttons sit in the card's header, next to the count.
    var head = c.querySelector('.jj-card-head');
    var hint = head.querySelector('.jj-card-hint');
    var right = el('div', 'jj-wpheadtools');
    right.appendChild(hint);
    right.appendChild(tools);
    head.appendChild(right);
    var list = el('div', 'jj-wplist');
    c.appendChild(list);
    if (!items.length) { list.appendChild(el('div', 'jj-empty', 'Nothing here yet.')); return c; }
    var sorted = items.slice().sort(function (a, b) {
      var A = a.status === 'active' || a.status === 'active-network' ? 0 : 1, B = b.status === 'active' || b.status === 'active-network' ? 0 : 1;
      return A - B || (a.title || a.name).localeCompare(b.title || b.name);
    });
    J.paginate(list, sorted, function (it) { return itemRow(kind, it); }, { size: 10 });
    return c;
  }

  function itemRow(kind, it) {
    var active = it.status === 'active' || it.status === 'active-network';
    var r = el('div', 'jj-wprow');
    var name = el('span', 'jj-tcell jj-tname');
    name.appendChild(el('strong', '', it.title || it.name));
    name.appendChild(el('small', '', it.name + ' · ' + (it.version || '?')));
    r.appendChild(name);
    var st = el('span', 'jj-tcell');
    var d = el('span', 'jj-dstate jj-dstate-' + (active ? 'on' : 'off'));
    d.appendChild(document.createTextNode(active ? 'Active' : 'Inactive'));
    st.appendChild(d);
    r.appendChild(st);
    var up = el('span', 'jj-tcell');
    if (it.update === 'available') { up.appendChild(el('span', 'jj-wpchip jj-wpchip-up', 'Update')); }
    r.appendChild(up);
    var act = el('span', 'jj-tcell jj-tacts');
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn');
    more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + (it.title || it.name)); more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = MORE_ICON;
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
      var items = [];
      if (kind === 'plugin') { items.push(active ? { label: 'Deactivate', run: function () { run('plugin-deactivate', it, 'Deactivating…'); } } : { label: 'Activate', run: function () { run('plugin-activate', it, 'Activating…'); } }); }
      else if (!active) { items.push({ label: 'Activate', run: function () { run('theme-activate', it, 'Activating…'); } }); }
      if (it.update === 'available') { items.push({ label: 'Update', run: function () { run(kind + '-update', it, 'Updating…'); } }); }
      if (!active) { items.push(null); items.push({ label: 'Delete…', danger: true, run: function () { removeItem(kind, it); } }); }
      if (!items.length) { J.toast('The active theme cannot be changed here. Activate another one first.'); return; }
      J.menu(wrap, items);
    });
    wrap.appendChild(more);
    act.appendChild(wrap);
    r.appendChild(act);
    return r;
  }

  function run(op, it, busy) {
    change({ op: op, slug: it.name }, busy).then(function () { J.toast('Done.'); return refresh(); }).catch(fail);
  }

  function removeItem(kind, it) {
    modal('Delete ' + (it.title || it.name) + '?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Its files are removed from the site. Its settings in the database stay, so installing it again brings them back.'));
      var go = btn('Delete ' + kind, 'fm-btn jj-addgo fm-danger', function () {
        go.disabled = true;
        change({ op: kind + '-delete', slug: it.name }, 'Deleting…').then(function () { close(); J.toast('Deleted.'); return refresh(); }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  }

  function addDialog(kind) {
    modal('Add ' + kind, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Type the name from its wordpress.org address, for example akismet for wordpress.org/' + kind + 's/akismet.'));
      var r = el('div', 'jj-frow');
      r.appendChild(el('label', 'jj-flabel', 'Name'));
      var inp = el('input', 'field');
      inp.placeholder = kind === 'plugin' ? 'akismet' : 'twentytwentyfive';
      inp.autocomplete = 'off'; inp.spellcheck = false; inp.autocapitalize = 'none'; inp.maxLength = 80;
      r.appendChild(inp);
      body.appendChild(r);
      var chk = el('label', 'jj-wpcheck');
      var cb = el('input'); cb.type = 'checkbox'; cb.checked = true;
      chk.appendChild(cb); chk.appendChild(document.createTextNode(' Activate it right after installing'));
      body.appendChild(chk);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = btn('Install', 'fm-btn fm-primary jj-addgo', start);
      body.appendChild(go);
      function start() {
        var slug = inp.value.trim().toLowerCase();
        if (!/^[a-z0-9][a-z0-9-]{0,79}$/.test(slug)) { msg.textContent = 'That is not a valid name.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          go.textContent = 'Installing…';
          return change({ op: kind + '-install', slug: slug }, 'Installing ' + slug + '…');
        }).then(function () {
          if (cb.checked) { return change({ op: kind + '-activate', slug: slug }, 'Activating…'); }
        }).then(function () { close(); J.toast('Installed ' + slug + '.'); return refresh(); }).catch(function (e) {
          go.disabled = false; go.textContent = 'Install'; msg.textContent = e.message === 'Cancelled.' ? '' : e.message;
        });
      }
      inp.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') { start(); } });
      setTimeout(function () { inp.focus(); }, 0);
    });
  }

  // ---- Clone and staging -----------------------------------------------------
  function cloneDialog() {
    modal('Clone ' + domain, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Makes a separate copy of this site on another domain: its files, and its own database with its own password. Every address in the copy points at the new domain. This site is only read.'));
      var r = el('div', 'jj-frow');
      r.appendChild(el('label', 'jj-flabel', 'Domain of the copy'));
      var inp = el('input', 'field');
      inp.value = 'staging.' + domain; inp.autocomplete = 'off'; inp.spellcheck = false; inp.autocapitalize = 'none'; inp.maxLength = 253;
      r.appendChild(inp);
      r.appendChild(el('div', 'jj-fhint', 'The domain must point at this server for the copy to be reachable.'));
      body.appendChild(r);
      var chk = el('label', 'jj-wpcheck');
      var cb = el('input'); cb.type = 'checkbox'; cb.checked = true;
      chk.appendChild(cb); chk.appendChild(document.createTextNode(' Staging copy: hide it from search engines'));
      body.appendChild(chk);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = btn('Create copy', 'fm-btn fm-primary jj-addgo', start);
      body.appendChild(go);
      function start() {
        var target = inp.value.trim().toLowerCase();
        if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(target)) { msg.textContent = 'That is not a valid domain.'; return; }
        if (target === domain) { msg.textContent = 'The copy needs a different domain.'; return; }
        go.disabled = true; inp.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          go.textContent = 'Copying the files and the database…';
          return J.withCode(function () { return J.post(base + '/wp/clone', { target: target, staging: cb.checked }); });
        }).then(function (r2) {
          if (r2.status !== 202) { throw new Error(r2.data.error || 'Could not start the copy.'); }
          return pollJob(r2.data.job);
        }).then(function () {
          body.textContent = '';
          body.appendChild(el('h2', 'd jj-dtitle', 'The copy is ready.'));
          body.appendChild(el('p', 'jj-dtext', target + ' is a separate site with its own database. Its users and passwords are the same as here.'));
          var open = btn('Manage ' + target, 'fm-btn fm-primary jj-addgo', function () { close(); J.go('/sites/' + encodeURIComponent(target) + '/wordpress'); });
          body.appendChild(open);
        }).catch(function (e) {
          go.disabled = false; inp.disabled = false; go.textContent = 'Create copy';
          msg.textContent = e.message === 'Cancelled.' ? '' : e.message;
        });
      }
      inp.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') { start(); } });
      setTimeout(function () { inp.select(); }, 0);
    });
  }

  // Push this staging copy to the live site it was cloned from.
  function pushDialog() {
    var live = S.stagingOf;
    modal('Push to ' + live, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Replaces parts of ' + live + ' with this staging site. A backup of ' + live + ' (files and database) is taken first and kept. ' + live + ' shows a short maintenance page during the swap. If anything fails, ' + live + ' is put back as it was. This staging site is only read.'));
      var r = el('div', 'jj-frow');
      r.appendChild(el('label', 'jj-flabel', 'What to push'));
      var scope = el('select', 'field');
      [['both', 'Files and database'], ['files', 'Files only (code, themes, plugins)'], ['database', 'Database only']].forEach(function (o) {
        var opt = el('option', '', o[1]); opt.value = o[0]; scope.appendChild(opt);
      });
      r.appendChild(scope);
      body.appendChild(r);
      function check(label, on) {
        var l = el('label', 'jj-wpcheck'); var c = el('input'); c.type = 'checkbox'; c.checked = on;
        l.appendChild(c); l.appendChild(document.createTextNode(' ' + label)); body.appendChild(l);
        return c;
      }
      var up = check('Also push uploads (replaces the media library of ' + live + ')', false);
      var users = check('Keep the users and passwords of ' + live, true);
      var warn = el('p', 'jj-fhint', '');
      body.appendChild(warn);
      function sync() {
        var s = scope.value;
        up.disabled = s === 'database'; if (up.disabled) { up.checked = false; }
        users.disabled = s === 'files';
        warn.textContent = s === 'files' ? 'wp-config.php, the panel helpers and the object cache of ' + live + ' are kept.' :
          'Everything written on ' + live + ' since the copy was made (posts, comments, orders, form entries) is replaced by the staging database' + (users.checked ? ', except its users.' : ', its users too.');
      }
      scope.addEventListener('change', sync); users.addEventListener('change', sync); sync();
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = btn('Back up and push', 'fm-btn fm-primary jj-addgo', start);
      body.appendChild(go);
      function start() {
        J.ask({ title: 'Replace ' + live + '?', text: 'The ' + (scope.value === 'both' ? 'files and the database' : scope.value) + ' of ' + live + ' are replaced with those of ' + domain + '. A backup of ' + live + ' is taken first and kept.', confirm: 'Back up and push', danger: true, type: live }).then(function (ok) {
          if (!ok) { throw new Error('Cancelled.'); }
          go.disabled = true; scope.disabled = true; msg.textContent = '';
          return J.confirm2FA();
        }).then(function () {
          go.textContent = 'Backing up ' + live + ' and pushing…';
          return J.withCode(function () {
            return J.post(base + '/wp/push', { scope: scope.value, uploads: up.checked && scope.value !== 'database', skip_users: users.checked && scope.value !== 'files' });
          });
        }).then(function (r2) {
          if (r2.status !== 202) { throw new Error(r2.data.error || 'Could not start the push.'); }
          return pollJob(r2.data.job);
        }).then(function (res) {
          res = res || {};
          body.textContent = '';
          body.appendChild(el('h2', 'd jj-dtitle', live + ' is updated.'));
          body.appendChild(el('p', 'jj-dtext', 'The backup taken first is kept in Backups: ' + [res.backup_files, res.backup_database].filter(Boolean).join(' and ') + '.'));
          var a = el('a', 'fm-btn fm-primary jj-addgo', 'Manage ' + live);
          a.href = '/sites/' + encodeURIComponent(live) + '/wordpress';
          body.appendChild(a);
        }).catch(function (e) {
          go.disabled = false; scope.disabled = false; go.textContent = 'Back up and push';
          msg.textContent = e.message === 'Cancelled.' ? '' : e.message;
        });
      }
    });
  }

  // ---- Users -----------------------------------------------------------------
  function password() {
    var abc = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789';
    var a = new Uint8Array(20); crypto.getRandomValues(a);
    return Array.prototype.map.call(a, function (x) { return abc[x % abc.length]; }).join('');
  }
  function resetPassword(u) {
    modal('Reset the password of ' + u.user_login, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Sets this password at once. They are signed out everywhere. Copy it now: it is not shown again.'));
      var r = el('div', 'jj-frow');
      r.appendChild(el('label', 'jj-flabel', 'New password'));
      var inp = el('input', 'field jj-mono'); inp.value = password(); inp.autocomplete = 'off'; inp.spellcheck = false;
      r.appendChild(inp);
      body.appendChild(r);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = btn('Set password', 'fm-btn fm-primary jj-addgo', function () {
        if (inp.value.length < 12) { msg.textContent = 'Use at least 12 characters.'; return; }
        go.disabled = true; msg.textContent = '';
        change({ op: 'user-password', user_id: u.ID, password: inp.value }, 'Saving…').then(function () { close(); J.toast('Password changed for ' + u.user_login + '.'); }).catch(function (e) {
          go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message;
        });
      });
      body.appendChild(go);
    });
  }
  function usersCard() {
    var c = card('Users', S.users.length + (S.users.length === 1 ? ' user' : ' users'));
    var list = el('div', 'jj-wplist');
    c.appendChild(list);
    J.paginate(list, S.users, function (u) {
      var r = el('div', 'jj-wprow jj-wpuser');
      var name = el('span', 'jj-tcell jj-tname');
      name.appendChild(el('strong', '', u.user_login));
      name.appendChild(el('small', '', u.user_email));
      r.appendChild(name);
      var role = el('span', 'jj-tcell');
      role.appendChild(el('span', 'jj-tsub', (u.roles || '').replace(/,/g, ', ')));
      r.appendChild(role);
      var act = el('span', 'jj-tcell jj-tacts');
      var wrap = el('span', 'fm-morewrap');
      var more = el('button', 'fm-btn fm-small fm-morebtn');
      more.type = 'button'; more.setAttribute('aria-label', 'Actions for ' + u.user_login); more.setAttribute('aria-haspopup', 'menu');
      more.innerHTML = MORE_ICON;
      more.addEventListener('click', function (ev) {
        ev.stopPropagation();
        if (J.isMenuOpenIn(wrap)) { document.body.click(); return; }
        J.menu(wrap, [{ label: 'Log in as ' + u.user_login, run: function () { loginAs(u); } }, { label: 'Reset password…', run: function () { resetPassword(u); } }]);
      });
      wrap.appendChild(more);
      act.appendChild(wrap);
      r.appendChild(act);
      return r;
    }, { size: 5 });
    return c;
  }

  // ---- Page ------------------------------------------------------------------
  function notInstalled() {
    box.textContent = '';
    var c = card('WordPress is not installed here');
    c.appendChild(el('p', 'jj-dtext', 'This is a PHP site without WordPress. Install it from the site’s Overview page: the database and the admin account are set up in one step.'));
    var a = el('a', 'fm-btn fm-primary', 'Go to Overview');
    a.href = '/sites/' + encodeURIComponent(domain);
    c.appendChild(a);
    box.appendChild(c);
  }

  function draw() {
    S.drawn = true;
    box.textContent = '';
    box.appendChild(summary());
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    left.appendChild(listCard('plugin', S.plugins, 'Plugins'));
    left.appendChild(listCard('theme', S.themes, 'Themes'));
    right.appendChild(settings());
    right.appendChild(usersCard());
    if (S.readonly) {
      var n = card('Code is read-only');
      n.appendChild(el('p', 'jj-dtext', 'Installing, updating and deleting need writable code. Switch it in Protection, then come back.'));
      right.insertBefore(n, right.firstChild);
    }
    box.appendChild(left); box.appendChild(right);
  }

  function data(res) { return (res && res.data) || []; }

  // What was shown last time is shown again at once; the page then catches up.
  var CACHE = 'jj-wp-' + domain;
  function cacheGet() { try { return JSON.parse(window.sessionStorage.getItem(CACHE) || 'null'); } catch (e) { return null; } }
  function cachePut() {
    try { window.sessionStorage.setItem(CACHE, JSON.stringify({ info: S.info, plugins: S.plugins, themes: S.themes, users: S.users, core: S.core, coreAt: S.coreAt, server: S.server, tls: S.tls, readonly: S.readonly, stagingOf: S.stagingOf })); } catch (e) { /* nothing to keep it in */ }
  }
  function snapshotOfState() { return JSON.stringify([S.info, S.plugins, S.themes, S.users, S.core, S.server, S.tls, S.readonly, S.stagingOf]); }

  // Looking for a new WordPress goes to wordpress.org, so it never holds the page
  // up (no loading bar) and is asked at most every half hour.
  function checkCore() {
    if (S.coreAt && Date.now() - S.coreAt < 30 * 60 * 1000) { return; }
    fetch(base + '/wp/updates', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (u) {
      if (!u || u.error) { return; }
      var list = u.unknown ? [] : data(u);
      if (!u.unknown) { S.coreAt = Date.now(); }
      var before = snapshotOfState();
      S.core = list;
      if (snapshotOfState() !== before) { draw(); }
      cachePut();
    }).catch(function () { /* the check is optional */ });
  }

  function refresh() {
    return Promise.all([J.get(base + '/wp/info'), J.get(base + '/wp/plugins'), J.get(base + '/wp/themes'), J.get(base + '/wp/users'), J.get('/api/v1/sites')]).then(function (a) {
      var info = a[0];
      if (!info) { return; }
      if (info.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', info.error === 403 ? 'Only operators and administrators can see this.' : (typeof info.error === 'string' ? info.error : 'Could not read the site.'))); return; }
      if (info.installed === false) { notInstalled(); return; }
      var before = snapshotOfState();
      S.info = info.data || {};
      S.plugins = data(a[1]).filter(function (x) { return x.status === 'active' || x.status === 'active-network' || x.status === 'inactive'; }); S.themes = data(a[2]); S.users = data(a[3]);
      S.readonly = !!(a[1] && a[1].code_readonly);
      var sj = a[4];
      S.server = (sj && sj.webserver) || '';
      var site = ((sj && sj.sites) || []).filter(function (x) { return x.domain === domain; })[0];
      S.tls = !!(site && site.tls);
      S.stagingOf = (site && site.staging_of) || '';
      if (!S.drawn || snapshotOfState() !== before) { draw(); }
      cachePut();
      checkCore();
    });
  }

  // Until the first answer, the cards are there with quiet placeholders.
  function skeleton() {
    function line(w, h) { var d = el('div', 'jj-skel'); d.style.setProperty('width', w); d.style.setProperty('height', h || '14px'); return d; }
    function skelCard(title, rows) {
      var c = card(title);
      for (var i = 0; i < rows; i++) { var r = el('div', 'jj-skelrow'); r.appendChild(line('45%', '16px')); r.appendChild(line('18%', '16px')); c.appendChild(r); }
      return c;
    }
    box.textContent = '';
    var head = el('section', 'jj-card jj-wphead');
    head.appendChild(line('260px', '34px'));
    head.appendChild(line('180px', '14px'));
    box.appendChild(head);
    var left = el('div', 'jj-col'), right = el('div', 'jj-col');
    left.appendChild(skelCard('Plugins', 2)); left.appendChild(skelCard('Themes', 3));
    right.appendChild(skelCard('Settings', 3)); right.appendChild(skelCard('Users', 1));
    box.appendChild(left); box.appendChild(right);
  }

  var cached = cacheGet();
  if (cached && cached.info) {
    S.info = cached.info; S.plugins = cached.plugins || []; S.themes = cached.themes || []; S.users = cached.users || [];
    S.core = cached.core || null; S.coreAt = cached.coreAt || 0; S.server = cached.server || ''; S.tls = !!cached.tls; S.readonly = !!cached.readonly; S.stagingOf = cached.stagingOf || '';
    draw();
  } else {
    skeleton();
  }
  refresh();
})();
