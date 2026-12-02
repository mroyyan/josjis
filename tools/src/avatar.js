// The signed-in account: a round avatar in the header that opens a small menu
// below it with the account page and sign out.
(function () {
  'use strict';
  var out = document.getElementById('logout');
  if (!out || !out.parentNode) { return; }
  // The server name is a menu: pick which server to manage, or open the Servers page.
  var hostPill = document.getElementById('host');
  hostPill = hostPill && hostPill.parentNode && hostPill.parentNode.tagName === 'BUTTON' ? hostPill.parentNode : null;
  var csrfToken = '';
  function setupServerMenu() {
    if (!hostPill) { return; }
    hostPill.removeAttribute('tabindex');
    hostPill.removeAttribute('title');
    hostPill.setAttribute('aria-label', 'Managing this server. Choose a server.');
    hostPill.setAttribute('aria-haspopup', 'menu');
    hostPill.setAttribute('aria-expanded', 'false');
    var wrap = document.createElement('div');
    wrap.className = 'jj-who jj-srvwrap';
    hostPill.parentNode.insertBefore(wrap, hostPill);
    wrap.appendChild(hostPill);
    var menu = document.createElement('div');
    menu.className = 'jj-menu jj-srvmenu';
    menu.setAttribute('role', 'menu');
    menu.hidden = true;
    wrap.appendChild(menu);
    var loaded = 0;
    function item(text, cls) { var b = document.createElement('button'); b.type = 'button'; b.className = 'jj-menu-item' + (cls ? ' ' + cls : ''); b.setAttribute('role', 'menuitem'); b.textContent = text; return b; }
    function radio(text, on) { var b = item(text, 'jj-srvradio' + (on ? ' on' : '')); b.setAttribute('role', 'menuitemradio'); b.setAttribute('aria-checked', on ? 'true' : 'false'); return b; }
    function choose(name) {
      fetch('/api/v1/servers/select', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrfToken, 'X-Requested-With': 'josjis' },
        body: JSON.stringify({ name: name })
      }).then(function (r) {
        if (!r.ok) { return; }
        loaded = 0;
        if (window.JJHdr) { window.JJHdr.save({ host: '' }); }
        if (window.JJRouter) { window.JJRouter.go('/'); } else { window.location.assign('/'); }
      });
    }
    function fill(j) {
      menu.textContent = '';
      var head = document.createElement('div');
      head.className = 'jj-menu-who';
      var nm = document.createElement('div'); nm.className = 'jj-menu-name'; nm.textContent = 'Managing';
      head.appendChild(nm);
      menu.appendChild(head);
      var all = [{ name: 'local', label: 'This server' }].concat(((j && j.servers) || []).map(function (s) { return { name: s.name, label: s.name }; }));
      all.forEach(function (s) {
        var b = radio(s.label, j && j.selected === s.name);
        b.addEventListener('click', function () { close(false); if (!(j && j.selected === s.name)) { choose(s.name); } });
        menu.appendChild(b);
      });
      var sep = document.createElement('div'); sep.className = 'jj-menu-sep'; menu.appendChild(sep);
      var all2 = document.createElement('a');
      all2.className = 'jj-menu-item'; all2.href = '/servers'; all2.setAttribute('role', 'menuitem'); all2.textContent = 'Manage servers…';
      all2.addEventListener('click', function () { close(false); });
      menu.appendChild(all2);
    }
    function close(focus) { menu.hidden = true; hostPill.setAttribute('aria-expanded', 'false'); if (focus) { hostPill.focus(); } }
    function open() {
      menu.hidden = false;
      hostPill.setAttribute('aria-expanded', 'true');
      if (Date.now() - loaded > 20000) {
        if (!menu.firstChild) { var l = document.createElement('div'); l.className = 'jj-menu-who'; l.textContent = 'Loading…'; menu.appendChild(l); }
        fetch('/api/v1/servers', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (j) {
          if (j && !j.error) { loaded = Date.now(); fill(j); } else { fill(null); }
        });
      }
    }
    hostPill.addEventListener('click', function (e) { e.stopPropagation(); if (menu.hidden) { open(); } else { close(true); } });
    document.addEventListener('click', function (e) { if (!wrap.contains(e.target)) { close(false); } });
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && !menu.hidden) { close(true); } });
  }
  setupServerMenu();

  var KEY = 'jj-hdr';
  function load() { try { return JSON.parse(window.sessionStorage.getItem(KEY) || 'null') || {}; } catch (e) { return {}; } }
  function save(patch) { try { var c = load(); Object.keys(patch).forEach(function (k) { c[k] = patch[k]; }); window.sessionStorage.setItem(KEY, JSON.stringify(c)); } catch (e) { /* storage may be off */ } }
  // util.js and app.js tell us the server name and version once they know them.
  window.JJHdr = { save: save, forget: function () { try { window.sessionStorage.removeItem(KEY); } catch (e) { /* ignore */ } } };

  var cached = load();
  var hostEl = document.getElementById('host');
  if (hostEl && cached.host) { hostEl.textContent = cached.host; }
  var verEl = document.getElementById('ver');
  if (verEl && cached.ver) { verEl.textContent = cached.ver; }

  var tints = ['#CFFF4A', '#B79CFF', '#FF9F6B', '#9ED8FF'];
  var current = null;

  // These handlers belong to the header, which stays across pages: the router must not remove them.
  function render(u) { if (window.JJRouter) { window.JJRouter.untracked(function () { renderNow(u); }); } else { renderNow(u); } }
  function renderNow(u) {
    if (!u || !u.username) { return; }
    var key = u.username + '|' + (u.role || '');
    if (current === key) { return; }
    current = key;
    var old = document.getElementById('jj-who');
    var sum = 0, i;
    for (i = 0; i < u.username.length; i++) { sum += u.username.charCodeAt(i); }
    var role = u.role ? u.role.charAt(0).toUpperCase() + u.role.slice(1) : '';

    var wrap = document.createElement('div');
    wrap.className = 'jj-who';
    wrap.id = 'jj-who';
    var btn = document.createElement('button');
    btn.type = 'button';
    btn.id = 'jj-avatar';
    btn.className = 'jj-avatar';
    btn.textContent = u.username.charAt(0).toUpperCase();
    btn.style.setProperty('--jj-tint', tints[sum % tints.length]);
    btn.setAttribute('aria-haspopup', 'menu');
    btn.setAttribute('aria-expanded', 'false');
    btn.setAttribute('aria-label', 'Account menu for ' + u.username);

    var menu = document.createElement('div');
    menu.className = 'jj-menu';
    menu.setAttribute('role', 'menu');
    menu.hidden = true;
    var who = document.createElement('div');
    who.className = 'jj-menu-who';
    var nm = document.createElement('div');
    nm.className = 'jj-menu-name';
    nm.textContent = u.username;
    var rl = document.createElement('div');
    rl.className = 'jj-menu-role';
    rl.textContent = role;
    who.appendChild(nm); who.appendChild(rl);
    var acc = document.createElement('a');
    acc.className = 'jj-menu-item';
    acc.href = '/account';
    acc.setAttribute('role', 'menuitem');
    acc.textContent = 'Account';
    var so = document.createElement('button');
    so.type = 'button';
    so.className = 'jj-menu-item';
    so.setAttribute('role', 'menuitem');
    so.textContent = 'Sign out';
    // Signing out asks first; nothing is forgotten or sent until it is confirmed.
    function confirmSignOut() {
      close(false);
      var dlg = document.createElement('dialog');
      dlg.className = 'jj-dialog jj-ask';
      var h = document.createElement('h2'); h.className = 'd jj-dtitle'; h.textContent = 'Sign out?';
      var p = document.createElement('p'); p.className = 'jj-dtext'; p.textContent = 'You will need your password and an authenticator code to sign in again.';
      var row = document.createElement('div'); row.className = 'jj-ask-row';
      var no = document.createElement('button'); no.type = 'button'; no.className = 'fm-btn'; no.textContent = 'Cancel';
      var yes = document.createElement('button'); yes.type = 'button'; yes.className = 'fm-btn fm-primary'; yes.textContent = 'Sign out';
      no.addEventListener('click', function () { dlg.close(); });
      yes.addEventListener('click', function () { yes.disabled = true; window.JJHdr.forget(); out.click(); });
      dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
      row.appendChild(no); row.appendChild(yes);
      [h, p, row].forEach(function (x) { dlg.appendChild(x); });
      document.body.appendChild(dlg);
      dlg.showModal();
      no.focus();
    }
    so.addEventListener('click', confirmSignOut);
    menu.appendChild(who); menu.appendChild(acc); menu.appendChild(so);

    function close(focus) {
      menu.hidden = true;
      btn.setAttribute('aria-expanded', 'false');
      if (focus) { btn.focus(); }
    }
    function open() {
      menu.hidden = false;
      btn.setAttribute('aria-expanded', 'true');
      acc.focus();
    }
    btn.addEventListener('click', function () { if (menu.hidden) { open(); } else { close(true); } });
    document.addEventListener('click', function (e) { if (!wrap.contains(e.target)) { close(false); } });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !menu.hidden) { close(true); }
    });
    menu.addEventListener('keydown', function (e) {
      var items = [acc, so], k = items.indexOf(document.activeElement);
      if (e.key === 'ArrowDown') { e.preventDefault(); items[(k + 1) % items.length].focus(); }
      if (e.key === 'ArrowUp') { e.preventDefault(); items[(k + items.length - 1) % items.length].focus(); }
    });

    wrap.appendChild(btn); wrap.appendChild(menu);
    var ph = document.getElementById('jj-who-ph');
    if (old && old.parentNode) { old.parentNode.replaceChild(wrap, old); }
    else if (ph && ph.parentNode) { ph.parentNode.replaceChild(wrap, ph); }
    else { out.parentNode.insertBefore(wrap, out); }
    out.parentNode.classList.add('jj-has-avatar');
  }

  // First paint: the account from the last page. Then check it with the server.
  if (cached.user) { render(cached.user); }
  fetch('/api/v1/me', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (j) {
    if (j && j.csrf) { csrfToken = j.csrf; }
    // A user limited to some sites (team access) manages this server's sites only.
    if (j && j.sites && hostPill && hostPill.parentNode) { hostPill.parentNode.hidden = true; }
    var u = j && j.user;
    if (!u || !u.username) { return; }
    save({ user: u });
    render(u);
  });
  // From here on, what the page's own script adds belongs to the page.
  if (window.JJRouter) { window.JJRouter.track(true); }
})();
