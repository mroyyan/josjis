// The signed-in account: a round avatar in the header that opens a small menu
// below it with the account page and sign out.
(function () {
  'use strict';
  var out = document.getElementById('logout');
  if (!out || !out.parentNode) { return; }
  // The server name is where you pick which server to manage (the Servers page).
  // util.js wires it on most pages; the dashboard has no util.js, so do it here.
  var hostPill = document.getElementById('host');
  hostPill = hostPill && hostPill.parentNode && hostPill.parentNode.tagName === 'BUTTON' ? hostPill.parentNode : null;
  if (hostPill && !window.JJ) {
    hostPill.removeAttribute('tabindex');
    var bindHost = function () { hostPill.addEventListener('click', function () { if (window.JJRouter) { window.JJRouter.go('/servers'); } else { window.location.assign('/servers'); } }); };
    if (window.JJRouter) { window.JJRouter.untracked(bindHost); } else { bindHost(); }
  }
  if (hostPill) {
    hostPill.title = 'The server you are managing. Click to switch servers.';
    hostPill.setAttribute('aria-label', 'Managing this server. Switch servers.');
  }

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
    so.addEventListener('click', function () { window.JJHdr.forget(); out.click(); });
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
    var u = j && j.user;
    if (!u || !u.username) { return; }
    save({ user: u });
    render(u);
  });
  // From here on, what the page's own script adds belongs to the page.
  if (window.JJRouter) { window.JJRouter.track(true); }
})();
