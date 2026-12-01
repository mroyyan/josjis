(function () {
  'use strict';
  var J = window.JJ;
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/files$/) || [])[1] || '');
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  var cwd = '';
  var editing = null;
  var msg = document.getElementById('msg');
  var MAX = 256 * 1024;
  document.getElementById('back').href = '/sites/' + encodeURIComponent(site) + '/deployments';
  document.getElementById('site').textContent = site;

  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  function join(a, b) { return a ? a + '/' + b : b; }
  function size(n) { return n < 1024 ? n + ' B' : n < 1048576 ? Math.round(n / 1024) + ' KB' : (n / 1048576).toFixed(1) + ' MB'; }

  // Sensitive calls need a recent code. Try first; if the agent asks for one, use the code box.
  function call(path, body) {
    return J.post(base + path, body).then(function (r) {
      if (r.status === 403 && r.data && r.data.code === 'reauth_required') {
        var c = document.getElementById('fcode').value.trim();
        if (!c) { throw new Error('Enter your authenticator code first.'); }
        return J.post('/api/v1/auth/reauth', { code: c }).then(function (a) {
          if (a.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
          document.getElementById('fcode').value = '';
          return J.post(base + path, body);
        });
      }
      return r;
    }).then(function (r) {
      if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'It did not work.'); }
      return r.data;
    });
  }

  function load() {
    document.getElementById('cwd').textContent = '/' + cwd;
    return J.get(base + '/files' + (cwd ? '?path=' + encodeURIComponent(cwd) : '')).then(function (j) {
      var list = document.getElementById('list');
      if (!j) { return; }
      list.textContent = '';
      if (j.error) { list.appendChild(J.el('div', 'u1qazhe3', j.error === 403 ? 'Only administrators can use the file manager.' : 'Could not list this folder. Is this a PHP site?')); return; }
      if (!j.entries.length) { list.appendChild(J.el('div', 'u1qazhe3 empty', 'This folder is empty.')); }
      j.entries.forEach(function (e) {
        var row = J.el('div', 'frow');
        var name = J.el('span', 'fn', (e.kind === 'dir' ? '▸ ' : e.kind === 'link' ? '↪ ' : '') + e.name);
        row.appendChild(name);
        row.appendChild(J.el('span', 'fm', e.kind === 'file' ? size(e.size) : e.kind));
        row.appendChild(J.el('span', 'fm', e.mode));
        if (e.kind === 'dir') {
          name.addEventListener('click', function () { cwd = join(cwd, e.name); load(); });
        } else if (e.kind === 'file') {
          name.addEventListener('click', function () { open(join(cwd, e.name)); });
        }
        var ren = J.el('button', 'udnaj25', 'Rename'); ren.type = 'button';
        ren.addEventListener('click', function () {
          var n = window.prompt('New name for ' + e.name + ':', e.name);
          if (!n || n === e.name) { return; }
          call('/files/rename', { path: join(cwd, e.name), to: join(cwd, n) }).then(function () { say('Renamed.'); load(); }).catch(function (x) { say(x.message, true); });
        });
        var del = J.el('button', 'udnaj25', 'Delete'); del.type = 'button';
        del.addEventListener('click', function () {
          if (!window.confirm('Delete ' + e.name + (e.kind === 'dir' ? ' and everything in it' : '') + '? This cannot be undone.')) { return; }
          call('/files/delete', { path: join(cwd, e.name), recursive: e.kind === 'dir' }).then(function () { say('Deleted.'); load(); }).catch(function (x) { say(x.message, true); });
        });
        row.appendChild(ren); row.appendChild(del);
        list.appendChild(row);
      });
      if (j.truncated) { list.appendChild(J.el('div', 'u1qazhe3', 'Only the first 1000 entries are shown.')); }
    });
  }

  function open(path) {
    say('');
    call('/files/read', { path: path }).then(function (d) {
      editing = { path: path, create: false };
      document.getElementById('etitle').textContent = path;
      document.getElementById('etext').value = d.content;
      document.getElementById('editor').hidden = false;
    }).catch(function (x) { say(x.message, true); });
  }

  document.getElementById('esave').addEventListener('click', function () {
    if (!editing) { return; }
    var text = document.getElementById('etext').value;
    if (new Blob([text]).size > MAX) { say('The text is larger than 256 KB.', true); return; }
    call('/files/write', { path: editing.path, content: text, overwrite: !editing.create }).then(function () {
      say('Saved ' + editing.path + '.'); editing.create = false; load();
    }).catch(function (x) { say(x.message, true); });
  });
  document.getElementById('eclose').addEventListener('click', function () { editing = null; document.getElementById('editor').hidden = true; });

  document.getElementById('up').addEventListener('click', function () { cwd = cwd.indexOf('/') >= 0 ? cwd.slice(0, cwd.lastIndexOf('/')) : ''; load(); });
  document.getElementById('newfile').addEventListener('click', function () {
    var n = document.getElementById('newname').value.trim();
    if (!n) { say('Type a name first.', true); return; }
    editing = { path: join(cwd, n), create: true };
    document.getElementById('etitle').textContent = editing.path + ' (new)';
    document.getElementById('etext').value = '';
    document.getElementById('editor').hidden = false;
  });
  document.getElementById('mkdir').addEventListener('click', function () {
    var n = document.getElementById('newname').value.trim();
    if (!n) { say('Type a name first.', true); return; }
    call('/files/mkdir', { path: join(cwd, n) }).then(function () { say('Folder created.'); document.getElementById('newname').value = ''; load(); }).catch(function (x) { say(x.message, true); });
  });
  document.getElementById('upbtn').addEventListener('click', function () {
    var f = document.getElementById('upl').files[0];
    if (!f) { say('Choose a file first.', true); return; }
    if (f.size > MAX || f.size === 0) { say('The file must be between 1 byte and 256 KB.', true); return; }
    var rd = new FileReader();
    rd.onload = function () {
      var b64 = String(rd.result).split(',')[1] || '';
      call('/files/upload', { path: join(cwd, f.name), data: b64, overwrite: false }).then(function () { say('Uploaded ' + f.name + '.'); document.getElementById('upl').value = ''; load(); }).catch(function (x) { say(x.message, true); });
    };
    rd.readAsDataURL(f);
  });

  load();
})();
