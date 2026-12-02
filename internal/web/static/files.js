// A file manager for one website: a path bar, a toolbar, a list that opens
// folders and files, and an editor in place of the list. Everything goes
// through the same confined API as before.
(function () {
  'use strict';
  var J = window.JJ;
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/files$/) || [])[1] || '');
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  var root = document.getElementById('fm');
  if (!root || !site) { return; }
  var MAX = 256 * 1024;
  var cwd = '';
  var editing = null;
  var toastTimer = null;
  var selected = {};        // names in the current folder
  var clipboard = null;     // { mode: 'copy' | 'cut', paths: [...] }
  var entriesNow = [];

  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function join(a, b) { return a ? a + '/' + b : b; }
  function size(n) { return n < 1024 ? n + ' B' : n < 1048576 ? Math.round(n / 1024) + ' KB' : (n / 1048576).toFixed(1) + ' MB'; }

  var ICONS = {
    dir: '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>',
    file: '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>',
    link: '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 0 0-5.7 0l-3 3A4 4 0 0 0 11 18.7l1-1"/></svg>',
    up: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 19V5M5 12l7-7 7 7"/></svg>',
    more: '<svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>',
    plus: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg>'
  };
  function icon(kind) { var s = el('span', 'fm-icon fm-icon-' + kind); s.innerHTML = ICONS[kind] || ICONS.file; return s; }
  function button(label, cls, svg) {
    var b = el('button', 'fm-btn ' + (cls || ''));
    b.type = 'button';
    if (svg) { var i = el('span', 'fm-btn-icon'); i.innerHTML = ICONS[svg]; b.appendChild(i); }
    b.appendChild(document.createTextNode(label));
    return b;
  }

  // ---- A small dialog for one question (a name, or the authenticator code) ----
  function ask(title, text, field) {
    return new Promise(function (resolve) {
      var dlg = document.createElement('dialog');
      dlg.className = 'jj-dialog jj-ask';
      var form = el('form');
      form.noValidate = true;
      form.appendChild(el('h2', 'd jj-dtitle', title));
      if (text) { form.appendChild(el('p', 'jj-dtext', text)); }
      var input = el('input', 'field');
      input.autocomplete = 'off'; input.spellcheck = false;
      if (field.placeholder) { input.placeholder = field.placeholder; }
      if (field.value) { input.value = field.value; }
      input.setAttribute('aria-label', field.label || title);
      form.appendChild(input);
      var row = el('div', 'jj-ask-row');
      var ok = button(field.ok || 'OK', 'fm-primary');
      ok.type = 'submit';
      row.appendChild(ok);
      form.appendChild(row);
      var cancel = el('button', 'jj-dclose');
      cancel.type = 'button';
      cancel.setAttribute('aria-label', 'Close');
      cancel.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
      dlg.appendChild(cancel);
      dlg.appendChild(form);
      var done = false;
      function finish(v) { if (done) { return; } done = true; dlg.close(); resolve(v); }
      cancel.addEventListener('click', function () { finish(null); });
      form.addEventListener('submit', function (e) { e.preventDefault(); var v = input.value.trim(); if (v) { finish(v); } });
      dlg.addEventListener('cancel', function (e) { e.preventDefault(); finish(null); });
      dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } if (!done) { done = true; resolve(null); } });
      document.body.appendChild(dlg);
      dlg.showModal();
      input.focus();
      if (field.value) { input.select(); }
    });
  }

  // Sensitive calls need a recent code. Try first; if the agent asks for one, ask for it.
  function call(path, body) {
    return J.post(base + path, body).then(function (r) {
      if (r.status === 403 && r.data && r.data.code === 'reauth_required') {
        return J.confirm2FA().then(function () { return J.post(base + path, body); });
      }
      return r;
    }).then(function (r) {
      if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'It did not work.'); }
      return r.data;
    });
  }

  // ---- Frame -----------------------------------------------------------------
  var card = el('section', 'fm-card');
  var bar = el('div', 'fm-bar');
  var crumbs = el('nav', 'fm-crumbs');
  crumbs.setAttribute('aria-label', 'Folder');
  var tools = el('div', 'fm-tools');
  var bUp = button('Upload', 'fm-primary', 'up');
  var bFile = button('New file', '', 'plus');
  var bDir = button('New folder', '', 'plus');
  var pick = el('input');
  pick.type = 'file'; pick.multiple = true; pick.hidden = true;
  tools.appendChild(bUp); tools.appendChild(bFile); tools.appendChild(bDir); tools.appendChild(pick);
  bar.appendChild(crumbs); bar.appendChild(tools);
  var selBar = el('div', 'fm-selbar');
  selBar.hidden = true;
  var pasteBar = el('div', 'fm-selbar fm-pastebar');
  pasteBar.hidden = true;
  var listBox = el('div', 'fm-list');
  var drop = el('div', 'fm-drop', 'Drop files to upload (up to 256 KB each)');
  drop.hidden = true;
  var toast = el('div', 'fm-toast');
  toast.setAttribute('role', 'status');
  card.appendChild(bar); card.appendChild(selBar); card.appendChild(pasteBar); card.appendChild(listBox); card.appendChild(drop); card.appendChild(toast);
  root.appendChild(card);

  function say(text, bad) {
    toast.textContent = text || '';
    toast.className = 'fm-toast' + (text ? ' on' : '') + (bad ? ' bad' : '');
    clearTimeout(toastTimer);
    if (text && !bad) { toastTimer = setTimeout(function () { say(''); }, 4000); }
  }

  function drawCrumbs() {
    crumbs.textContent = '';
    var parts = cwd ? cwd.split('/') : [];
    var home = el('button', 'fm-crumb' + (parts.length ? '' : ' on'), site);
    home.type = 'button';
    home.addEventListener('click', function () { go(''); });
    crumbs.appendChild(home);
    var acc = '';
    parts.forEach(function (p, i) {
      acc = join(acc, p);
      crumbs.appendChild(el('span', 'fm-sep', '/'));
      var b = el('button', 'fm-crumb' + (i === parts.length - 1 ? ' on' : ''), p);
      b.type = 'button';
      var target = acc;
      b.addEventListener('click', function () { go(target); });
      crumbs.appendChild(b);
    });
  }

  function go(path) {
    leaveEditor().then(function (ok) {
      if (!ok) { return; }
      cwd = path;
      load();
    });
  }

  // ---- List -------------------------------------------------------------------
  function names() { return Object.keys(selected).filter(function (k) { return selected[k]; }); }
  function fullPaths(list) { return list.map(function (n) { return join(cwd, n); }); }
  function isArchive(n) { return /\.(zip|tar|tar\.gz|tgz)$/i.test(n); }
  function entryOf(n) { return entriesNow.filter(function (x) { return x.name === n; })[0]; }
  function uniqueName(name) {
    var taken = {};
    entriesNow.forEach(function (x) { taken[x.name] = true; });
    if (!taken[name]) { return name; }
    var dot = name.lastIndexOf('.'), stem = dot > 0 ? name.slice(0, dot) : name, ext = dot > 0 ? name.slice(dot) : '';
    var n = stem + ' copy' + ext, i = 2;
    while (taken[n]) { n = stem + ' copy ' + i + ext; i++; }
    return n;
  }

  function load() {
    drawCrumbs();
    editing = null;
    selected = {};
    return J.get(base + '/files' + (cwd ? '?path=' + encodeURIComponent(cwd) : '')).then(function (j) {
      if (!j) { return; }
      listBox.textContent = '';
      listBox.classList.remove('fm-editing');
      if (j.error) { listBox.appendChild(el('div', 'fm-empty', j.error === 403 ? 'Only administrators can use the file manager.' : 'This folder could not be listed. The file manager is for PHP and static sites.')); return; }
      entriesNow = j.entries.slice().sort(function (a, b) {
        var da = a.kind === 'dir' ? 0 : 1, db = b.kind === 'dir' ? 0 : 1;
        return da !== db ? da - db : a.name.localeCompare(b.name);
      });
      var head = el('div', 'fm-row fm-head');
      var all = el('input', 'fm-check');
      all.type = 'checkbox';
      all.setAttribute('aria-label', 'Select all');
      all.addEventListener('change', function () {
        entriesNow.forEach(function (e) { selected[e.name] = all.checked && e.kind !== 'link'; });
        Array.prototype.forEach.call(listBox.querySelectorAll('.fm-rowcheck'), function (c) { c.checked = all.checked; });
        drawSelection();
      });
      head.appendChild(all);
      head.appendChild(el('span', 'fm-name', 'Name'));
      head.appendChild(el('span', 'fm-size', 'Size'));
      head.appendChild(el('span', 'fm-mode', 'Mode'));
      head.appendChild(el('span', 'fm-acts', ''));
      listBox.appendChild(head);
      if (cwd) {
        var up = el('div', 'fm-row fm-link');
        up.appendChild(el('span', 'fm-check-gap'));
        var un = el('button', 'fm-name fm-open');
        un.type = 'button';
        un.appendChild(icon('dir')); un.appendChild(el('span', '', '..'));
        un.addEventListener('click', function () { go(cwd.indexOf('/') >= 0 ? cwd.slice(0, cwd.lastIndexOf('/')) : ''); });
        up.appendChild(un);
        listBox.appendChild(up);
      }
      if (!entriesNow.length) { listBox.appendChild(el('div', 'fm-empty', 'This folder is empty. Upload files, or make a new one.')); }
      entriesNow.forEach(function (e) { listBox.appendChild(row(e)); });
      if (j.truncated) { listBox.appendChild(el('div', 'fm-empty', 'Only the first 1000 entries are shown.')); }
      drawSelection();
    });
  }

  // A small menu under a button.
  var openMenu = null;
  function closeMenu() { if (openMenu) { openMenu.parentNode && openMenu.parentNode.removeChild(openMenu); openMenu = null; } }
  document.addEventListener('click', function (e) { if (openMenu && !openMenu.contains(e.target) && !(e.target.closest && e.target.closest('.fm-morebtn'))) { closeMenu(); } });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape') { closeMenu(); } });
  function menu(anchor, items) {
    closeMenu();
    var m = el('div', 'fm-menu');
    m.setAttribute('role', 'menu');
    items.forEach(function (it) {
      if (!it) { m.appendChild(el('div', 'fm-menu-sep')); return; }
      var b = el('button', 'fm-menu-item' + (it.danger ? ' danger' : ''), it.label);
      b.type = 'button';
      b.setAttribute('role', 'menuitem');
      b.addEventListener('click', function () { closeMenu(); it.run(); });
      m.appendChild(b);
    });
    anchor.appendChild(m);
    openMenu = m;
    // Near the bottom of the window the menu opens upwards instead.
    var r = m.getBoundingClientRect();
    if (r.bottom > window.innerHeight - 8 && anchor.getBoundingClientRect().top > r.height + 16) { m.classList.add('up'); }
    var first = m.querySelector('button');
    if (first) { first.focus(); }
  }

  function row(e) {
    var r = el('div', 'fm-row');
    var chk = el('input', 'fm-check fm-rowcheck');
    chk.type = 'checkbox';
    chk.disabled = e.kind === 'link';
    chk.setAttribute('aria-label', 'Select ' + e.name);
    chk.addEventListener('change', function () { selected[e.name] = chk.checked; drawSelection(); });
    r.appendChild(chk);
    var open = el('button', 'fm-name fm-open');
    open.type = 'button';
    open.appendChild(icon(e.kind === 'dir' ? 'dir' : e.kind === 'link' ? 'link' : 'file'));
    open.appendChild(el('span', '', e.name));
    if (e.kind === 'dir') { open.addEventListener('click', function () { go(join(cwd, e.name)); }); }
    else if (e.kind === 'file') { open.addEventListener('click', function () { edit(join(cwd, e.name)); }); }
    else { open.disabled = true; }
    r.appendChild(open);
    r.appendChild(el('span', 'fm-size', e.kind === 'file' ? size(e.size) : '—'));
    var mode = el('button', 'fm-mode fm-modebtn', e.mode);
    mode.type = 'button';
    mode.title = 'Change permissions';
    mode.disabled = e.kind === 'link';
    mode.addEventListener('click', function () { permissions(e); });
    r.appendChild(mode);
    var acts = el('span', 'fm-acts');
    var wrap = el('span', 'fm-morewrap');
    var more = el('button', 'fm-btn fm-small fm-morebtn');
    more.type = 'button';
    more.setAttribute('aria-label', 'More for ' + e.name);
    more.setAttribute('aria-haspopup', 'menu');
    more.innerHTML = ICONS.more;
    more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (openMenu && openMenu.parentNode === wrap) { closeMenu(); return; }
      var items = [];
      if (e.kind === 'file') { items.push({ label: 'Edit', run: function () { edit(join(cwd, e.name)); } }); }
      if (e.kind === 'file') { items.push({ label: 'Download', run: function () { download(join(cwd, e.name)); } }); }
      if (e.kind === 'file' && isArchive(e.name)) { items.push({ label: 'Extract here…', run: function () { extract(e); } }); }
      items.push({ label: 'Rename', run: function () { rename(e); } });
      items.push({ label: 'Permissions…', run: function () { permissions(e); } });
      items.push(null);
      items.push({ label: 'Copy', run: function () { setClip('copy', [e.name]); } });
      items.push({ label: 'Cut', run: function () { setClip('cut', [e.name]); } });
      items.push({ label: 'Compress to zip…', run: function () { zipNames([e.name]); } });
      items.push(null);
      items.push({ label: 'Delete', danger: true, run: function () { removeNames([e.name]); } });
      if (e.kind === 'link') { items = items.filter(function (i) { return !i || /^(Rename|Delete)$/.test(i.label); }); }
      menu(wrap, items);
    });
    wrap.appendChild(more);
    acts.appendChild(wrap);
    r.appendChild(acts);
    return r;
  }

  // ---- Selection and clipboard bars -------------------------------------------
  function drawSelection() {
    var n = names();
    selBar.textContent = '';
    selBar.hidden = n.length === 0;
    if (n.length) {
      selBar.appendChild(el('span', 'fm-selcount', n.length + (n.length === 1 ? ' item selected' : ' items selected')));
      var g = el('span', 'fm-selbtns');
      var bCopy = button('Copy', 'fm-small'); bCopy.addEventListener('click', function () { setClip('copy', names()); });
      var bCut = button('Cut', 'fm-small'); bCut.addEventListener('click', function () { setClip('cut', names()); });
      var bZip = button('Zip', 'fm-small'); bZip.addEventListener('click', function () { zipNames(names()); });
      var bDel = button('Delete', 'fm-small fm-danger'); bDel.addEventListener('click', function () { removeNames(names()); });
      var bClr = button('Clear', 'fm-small fm-ghost'); bClr.addEventListener('click', function () { selected = {}; Array.prototype.forEach.call(listBox.querySelectorAll('input[type=checkbox]'), function (c) { c.checked = false; }); drawSelection(); });
      [bCopy, bCut, bZip, bDel, bClr].forEach(function (b) { g.appendChild(b); });
      selBar.appendChild(g);
    }
    pasteBar.textContent = '';
    pasteBar.hidden = !clipboard;
    if (clipboard) {
      pasteBar.appendChild(el('span', 'fm-selcount', clipboard.paths.length + (clipboard.paths.length === 1 ? ' item' : ' items') + (clipboard.mode === 'cut' ? ' ready to move here' : ' ready to copy here')));
      var g2 = el('span', 'fm-selbtns');
      var bPaste = button('Paste here', 'fm-small fm-primary'); bPaste.addEventListener('click', paste);
      var bNo = button('Cancel', 'fm-small fm-ghost'); bNo.addEventListener('click', function () { clipboard = null; drawSelection(); });
      g2.appendChild(bPaste); g2.appendChild(bNo);
      pasteBar.appendChild(g2);
    }
  }

  function setClip(mode, list) {
    clipboard = { mode: mode, paths: fullPaths(list) };
    selected = {};
    Array.prototype.forEach.call(listBox.querySelectorAll('input[type=checkbox]'), function (c) { c.checked = false; });
    drawSelection();
    say(list.length + (list.length === 1 ? ' item' : ' items') + (mode === 'cut' ? ' cut. Open the folder to move it to and press Paste.' : ' copied. Open the folder to copy it to and press Paste.'));
  }

  // Run steps one after another; report how many worked and the first error.
  function each(list, fn, doneText) {
    var ok = 0, chain = Promise.resolve();
    list.forEach(function (x) { chain = chain.then(function () { return fn(x); }).then(function () { ok++; }); });
    return chain.then(function () { say(doneText(ok)); }).catch(function (x) { say((ok ? ok + ' done, then: ' : '') + x.message, true); }).then(load);
  }

  function paste() {
    if (!clipboard) { return; }
    var clip = clipboard, taken = {};
    entriesNow.forEach(function (x) { taken[x.name] = true; });
    each(clip.paths, function (p) {
      var base0 = p.slice(p.lastIndexOf('/') + 1);
      var name = base0;
      if (clip.mode === 'cut') {
        if (parentDir(p) === cwd) { return Promise.resolve(); }
        if (taken[name]) { throw new Error(name + ' already exists here.'); }
      } else if (taken[name]) {
        var dot = name.lastIndexOf('.'), stem = dot > 0 ? name.slice(0, dot) : name, ext = dot > 0 ? name.slice(dot) : '', i = 1;
        name = stem + ' copy' + ext;
        while (taken[name]) { i++; name = stem + ' copy ' + i + ext; }
      }
      taken[name] = true;
      return call(clip.mode === 'cut' ? '/files/rename' : '/files/copy', { path: p, to: join(cwd, name) });
    }, function (n) { clipboard = null; return (clip.mode === 'cut' ? 'Moved ' : 'Copied ') + n + (n === 1 ? ' item.' : ' items.'); });
  }
  function parentDir(p) { return p.indexOf('/') >= 0 ? p.slice(0, p.lastIndexOf('/')) : ''; }

  function removeNames(list) {
    var label = list.length === 1 ? list[0] : list.length + ' items';
    var hasDir = list.some(function (n) { var e = entryOf(n); return e && e.kind === 'dir'; });
    ask('Delete ' + label + '?', hasDir ? 'Folders are removed with everything in them. It cannot be undone.' : 'This cannot be undone.', { label: 'Type DELETE to confirm', placeholder: 'DELETE', ok: 'Delete' }).then(function (v) {
      if (v === null) { return; }
      if (v !== 'DELETE') { throw new Error('Nothing was deleted: you did not type DELETE.'); }
      return each(list, function (n) { var e = entryOf(n); return call('/files/delete', { path: join(cwd, n), recursive: !!(e && e.kind === 'dir') }); }, function (n) { return 'Deleted ' + n + (n === 1 ? ' item.' : ' items.'); });
    }).catch(function (x) { say(x.message, true); });
  }

  function rename(e) {
    ask('Rename', e.name, { label: 'New name', value: e.name, ok: 'Rename' }).then(function (n) {
      if (!n || n === e.name) { return; }
      return call('/files/rename', { path: join(cwd, e.name), to: join(cwd, n) }).then(function () { say('Renamed.'); load(); });
    }).catch(function (x) { say(x.message, true); });
  }

  function zipNames(list) {
    var def = (list.length === 1 ? list[0].replace(/\.[^.]*$/, '') || list[0] : (cwd ? cwd.slice(cwd.lastIndexOf('/') + 1) : site)) + '.zip';
    ask('Compress to zip', list.length + (list.length === 1 ? ' item' : ' items') + ' into a new zip in this folder.', { label: 'Zip name', value: uniqueName(def), ok: 'Compress' }).then(function (n) {
      if (!n) { return; }
      if (!/\.zip$/i.test(n)) { n += '.zip'; }
      return call('/files/zip', { path: join(cwd, n), paths: fullPaths(list) }).then(function (d) {
        var st = d.stats || {};
        say('Made ' + n + ' with ' + (st.files || 0) + ' files' + (st.skipped ? ' (' + st.skipped + ' links skipped)' : '') + '.'); load();
      });
    }).catch(function (x) { say(x.message, true); });
  }

  function extract(e) {
    var def = e.name.replace(/\.(zip|tar\.gz|tgz|tar)$/i, '');
    ask('Extract ' + e.name, 'Into a folder here. Existing files are kept.', { label: 'Folder name', value: def, ok: 'Extract' }).then(function (f) {
      if (!f) { return; }
      return call('/files/extract', { path: join(cwd, e.name), to: join(cwd, f) }).then(function (d) {
        var st = d.stats || {};
        say('Extracted ' + (st.files || 0) + ' files into ' + f + (st.skipped ? ' (' + st.skipped + ' skipped: links or unsafe names)' : '') + '.'); load();
      });
    }).catch(function (x) { say(x.message, true); });
  }

  // Permissions: three rows of checkboxes and the number they make.
  function permissions(e) {
    var cur = String(e.mode || '0644').replace(/^0/, '');
    var dlg = document.createElement('dialog');
    dlg.className = 'jj-dialog jj-ask fm-perm';
    var form = el('form');
    form.noValidate = true;
    form.appendChild(el('h2', 'd jj-dtitle', 'Permissions'));
    form.appendChild(el('p', 'jj-dtext', e.name));
    var grid = el('div', 'fm-permgrid');
    var rows = [['Owner', 'The site’s own user'], ['Group', 'The web server'], ['Others', 'Everyone else on the server']];
    var boxes = [];
    grid.appendChild(el('span', '')); ['Read', 'Write', 'Run'].forEach(function (h) { grid.appendChild(el('span', 'fm-permh', h)); });
    rows.forEach(function (rw, ri) {
      var lab = el('span', 'fm-permwho');
      lab.appendChild(el('strong', '', rw[0])); lab.appendChild(el('small', '', rw[1]));
      grid.appendChild(lab);
      var d = parseInt(cur.charAt(ri) || '0', 10);
      [4, 2, 1].forEach(function (bit) {
        var c = el('input', 'fm-check');
        c.type = 'checkbox'; c.checked = (d & bit) !== 0;
        if (ri === 2 && bit === 2) { c.disabled = true; c.checked = false; c.title = 'Files that every user can change are not allowed.'; }
        c.setAttribute('aria-label', rw[0] + ' ' + (bit === 4 ? 'read' : bit === 2 ? 'write' : 'run'));
        boxes.push({ ri: ri, bit: bit, el: c });
        grid.appendChild(c);
      });
    });
    form.appendChild(grid);
    var num = el('input', 'field fm-permnum');
    num.value = cur; num.maxLength = 3; num.setAttribute('aria-label', 'Permissions as three digits');
    function fromBoxes() { var d = [0, 0, 0]; boxes.forEach(function (b) { if (b.el.checked) { d[b.ri] |= b.bit; } }); num.value = d.join(''); }
    function fromNum() { var v = num.value; if (!/^[0-7]{3}$/.test(v)) { return; } boxes.forEach(function (b) { b.el.checked = (parseInt(v.charAt(b.ri), 10) & b.bit) !== 0 && !(b.ri === 2 && b.bit === 2); }); }
    boxes.forEach(function (b) { b.el.addEventListener('change', fromBoxes); });
    num.addEventListener('input', fromNum);
    var presets = el('div', 'fm-presets');
    [['644', 'File'], ['755', 'Folder or program'], ['600', 'Private']].forEach(function (p) {
      var pb = button(p[0] + ' · ' + p[1], 'fm-small'); pb.addEventListener('click', function () { num.value = p[0]; fromNum(); });
      presets.appendChild(pb);
    });
    form.appendChild(el('div', 'jj-boxlabel fm-permlabel', 'As a number'));
    form.appendChild(num); form.appendChild(presets);
    var row2 = el('div', 'jj-ask-row');
    var ok = button('Apply', 'fm-primary'); ok.type = 'submit';
    row2.appendChild(ok); form.appendChild(row2);
    var closeB = el('button', 'jj-dclose'); closeB.type = 'button'; closeB.setAttribute('aria-label', 'Close');
    closeB.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    closeB.addEventListener('click', function () { dlg.close(); });
    dlg.appendChild(closeB); dlg.appendChild(form);
    dlg.addEventListener('close', function () { if (dlg.parentNode) { dlg.parentNode.removeChild(dlg); } });
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      var v = num.value.trim();
      if (!/^[0-7]{3}$/.test(v)) { say('Use three digits from 0 to 7, such as 644.', true); return; }
      dlg.close();
      call('/files/chmod', { path: join(cwd, e.name), mode: v }).then(function () { say('Permissions of ' + e.name + ' are now ' + v + '.'); load(); }).catch(function (x) { say(x.message, true); });
    });
    document.body.appendChild(dlg);
    dlg.showModal();
  }

  function download(path) {
    J.confirm2FA().then(function () {
      var a = document.createElement('a');
      a.href = base + '/files/download?path=' + encodeURIComponent(path);
      a.download = '';
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      say('Download started.');
    }).catch(function (x) { if (x.message !== 'Cancelled.') { say(x.message, true); } });
  }

  // ---- Editor (replaces the list) --------------------------------------------
  function dirty() { return editing && document.getElementById('fm-text') && document.getElementById('fm-text').value !== editing.original; }
  function leaveEditor() {
    if (!editing || !dirty()) { return Promise.resolve(true); }
    return J.ask({ title: 'Discard your changes?', text: 'What you changed in this file and did not save is lost.', confirm: 'Discard changes', danger: true });
  }

  function showEditor(path, text, create) {
    editing = { path: path, create: create, original: text };
    listBox.textContent = '';
    listBox.classList.add('fm-editing');
    var head = el('div', 'fm-ehead');
    var title = el('div', 'fm-etitle');
    title.appendChild(icon('file'));
    title.appendChild(el('span', '', path + (create ? ' (new)' : '')));
    var count = el('span', 'fm-ecount', '');
    var save = button('Save', 'fm-primary');
    var close = button('Close', '');
    head.appendChild(title); head.appendChild(count); head.appendChild(close); head.appendChild(save);
    var ta = el('textarea', 'fm-text');
    ta.id = 'fm-text'; ta.value = text; ta.spellcheck = false; ta.wrap = 'off';
    ta.setAttribute('aria-label', 'Contents of ' + path);
    listBox.appendChild(head); listBox.appendChild(ta);
    function tally() { var n = new Blob([ta.value]).size; count.textContent = size(n) + ' of 256 KB'; count.classList.toggle('bad', n > MAX); }
    ta.addEventListener('input', tally); tally();
    ta.addEventListener('keydown', function (e) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') { e.preventDefault(); save.click(); }
      if (e.key === 'Tab') { e.preventDefault(); var s = ta.selectionStart; ta.setRangeText('  ', s, ta.selectionEnd, 'end'); tally(); }
    });
    close.addEventListener('click', function () { leaveEditor().then(function (ok) { if (ok) { editing = null; load(); } }); });
    save.addEventListener('click', function () {
      if (new Blob([ta.value]).size > MAX) { say('The text is larger than 256 KB.', true); return; }
      call('/files/write', { path: editing.path, content: ta.value, overwrite: !editing.create }).then(function () {
        editing.original = ta.value; editing.create = false; say('Saved ' + editing.path + '.');
      }).catch(function (x) { say(x.message, true); });
    });
    ta.focus();
  }

  function edit(path) {
    say('');
    call('/files/read', { path: path }).then(function (d) { showEditor(path, d.content, false); }).catch(function (x) { say(x.message, true); });
  }

  // ---- Toolbar and drops -------------------------------------------------------
  bFile.addEventListener('click', function () {
    ask('New file', 'In /' + cwd, { label: 'File name', placeholder: 'index.html', ok: 'Create' }).then(function (n) { if (n) { showEditor(join(cwd, n), '', true); } });
  });
  bDir.addEventListener('click', function () {
    ask('New folder', 'In /' + cwd, { label: 'Folder name', placeholder: 'assets', ok: 'Create' }).then(function (n) {
      if (!n) { return; }
      return call('/files/mkdir', { path: join(cwd, n) }).then(function () { say('Folder created.'); load(); });
    }).catch(function (x) { say(x.message, true); });
  });
  bUp.addEventListener('click', function () { pick.click(); });
  pick.addEventListener('change', function () { upload(Array.prototype.slice.call(pick.files)); pick.value = ''; });

  function upload(files) {
    if (!files.length) { return; }
    var chain = Promise.resolve(), done = 0;
    files.forEach(function (f) {
      chain = chain.then(function () {
        if (f.size > MAX || f.size === 0) { throw new Error(f.name + ' must be between 1 byte and 256 KB.'); }
        return new Promise(function (resolve, reject) {
          var rd = new FileReader();
          rd.onload = function () { resolve(String(rd.result).split(',')[1] || ''); };
          rd.onerror = function () { reject(new Error('Could not read ' + f.name + '.')); };
          rd.readAsDataURL(f);
        }).then(function (b64) { return call('/files/upload', { path: join(cwd, f.name), data: b64, overwrite: false }); }).then(function () { done++; });
      });
    });
    chain.then(function () { say('Uploaded ' + done + (done === 1 ? ' file.' : ' files.')); }).catch(function (x) { say(x.message, true); }).then(load);
  }

  ['dragenter', 'dragover'].forEach(function (t) {
    card.addEventListener(t, function (e) { if (editing) { return; } e.preventDefault(); drop.hidden = false; });
  });
  card.addEventListener('dragleave', function (e) { if (e.target === drop || !card.contains(e.relatedTarget)) { drop.hidden = true; } });
  card.addEventListener('drop', function (e) {
    e.preventDefault(); drop.hidden = true;
    if (!editing && e.dataTransfer) { upload(Array.prototype.slice.call(e.dataTransfer.files)); }
  });
  window.addEventListener('beforeunload', function (e) { if (dirty()) { e.preventDefault(); e.returnValue = ''; } });

  load();
})();
