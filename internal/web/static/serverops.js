// Server: operating system updates, automatic updates, swap, time zone and host name.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('srv');
  if (!box) { return; }
  var role = '', busy = false;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.modal('That did not work', function (b) { b.appendChild(el('p', 'jj-dtext', e.message)); }); } }
  function mb(n) { return n >= 1024 ? (n / 1024) + ' GB' : n + ' MB'; }
  function gb(bytes) { return (bytes / 1073741824).toFixed(1) + ' GB'; }

  function pollJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2500); return; }
          if (j && j.state === 'ok') { resolve(j.result || {}); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }
  // Starts a task (asking for a code when needed) and waits for it.
  function task(path, body, text) {
    if (busy) { J.toast('Wait for the task that is running.'); return Promise.reject(new Error('Cancelled.')); }
    busy = true;
    return J.withCode(function () { return J.post(path, body); }, { text: text }).then(function (r) {
      if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start the task.'); }
      return pollJob(r.data.job);
    }).then(function (res) { busy = false; return res; }, function (e) { busy = false; throw e; });
  }
  function call(path, body, text) {
    return J.withCode(function () { return J.post(path, body); }, { text: text }).then(function (r) {
      if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
      return r.data;
    });
  }
  function adminOnly(btns, note) {
    if (role === 'admin') { return; }
    btns.forEach(function (b) { b.disabled = true; });
    if (note) { note.textContent = 'Only administrators can change this.'; }
  }

  // ---- Updates -------------------------------------------------------------------
  var upd = J.card('Operating system updates', '');
  var updState = el('div', 'jj-sh-state', 'Loading…');
  var reboot = el('div', 'jj-sh-reboot');
  reboot.hidden = true;
  var updList = el('div', 'jj-wplist jj-sh-pkgs');
  var updActs = el('div', 'jj-sh-acts');
  var checkBtn = el('button', 'fm-btn', 'Check again'); checkBtn.type = 'button';
  var secBtn = el('button', 'fm-btn fm-primary', 'Install security updates'); secBtn.type = 'button';
  var allBtn = el('button', 'fm-btn', 'Install all updates'); allBtn.type = 'button';
  updActs.appendChild(secBtn); updActs.appendChild(allBtn); updActs.appendChild(checkBtn);
  var updNote = el('div', 'jj-fhint', 'Updates come from the system’s own repositories. Changed configuration files are kept. The server is never restarted by the panel.');
  var autoRow = el('div', 'jj-sh-auto');
  var autoText = el('div', 'jj-compname2');
  autoText.appendChild(el('strong', '', 'Automatic security updates'));
  var autoSub = el('small', '', '…');
  autoText.appendChild(autoSub);
  var autoBtn = el('button', 'fm-btn', '…'); autoBtn.type = 'button';
  autoRow.appendChild(autoText); autoRow.appendChild(autoBtn);
  [updState, reboot, updList, updActs, updNote, autoRow].forEach(function (x) { upd.appendChild(x); });

  var tl = J.tiles([
    { key: 'upd', color: 'lime', label: 'Updates', value: '–', sub: 'Reading the package lists…' },
    { key: 'swap', color: 'purple', label: 'Swap', value: '–', sub: '…' },
    { key: 'host', color: 'yellow', label: 'Host name', value: '–', sub: '…' },
    { key: 'heal', color: 'dark', label: 'Auto-heal', value: '–', sub: '…' }
  ]);
  tl.querySelectorAll('.jj-tn')[2].classList.add('jj-tnsmall');

  function showUpdates(j) {
    var list = j.updates || [];
    tl.set('upd', list.length, list.length ? j.security + ' for security.' + (j.reboot_required ? ' A restart is needed.' : '') : (j.reboot_required ? 'Up to date. A restart is needed.' : 'Everything is up to date.'), list.length && j.security ? 'orange' : 'lime');
    updState.textContent = list.length ? list.length + (list.length === 1 ? ' update' : ' updates') + ', ' + j.security + ' for security.' : 'Everything is up to date.';
    if (j.truncated) { updState.textContent += ' Only the first ones are listed.'; }
    reboot.hidden = !j.reboot_required;
    reboot.textContent = 'A restart is needed to finish earlier updates' + (j.reboot_packages && j.reboot_packages.length ? ' (' + j.reboot_packages.join(', ') + ')' : '') + '. Restart the server yourself when it suits you.';
    secBtn.disabled = !j.security; allBtn.disabled = !list.length;
    adminOnly([secBtn, allBtn]);
    updList.textContent = '';
    if (!list.length) { return; }
    J.paginate(updList, list, function (u) {
      var r = el('div', 'jj-sh-pkg');
      var n = el('div', 'jj-compname2');
      n.appendChild(el('strong', '', u.name));
      n.appendChild(el('small', '', (u.current ? u.current + ' → ' : '') + u.version));
      r.appendChild(n);
      r.appendChild(el('span', 'jj-chkpill ' + (u.security ? 'jj-chk-warn' : ''), u.security ? 'Security' : 'Update'));
      return r;
    }, { size: 8 });
  }
  function loadUpdates() {
    return J.get('/api/v1/os/updates').then(function (j) {
      if (!j) { return; }
      if (j.error) { updState.textContent = j.error === 403 ? 'Only operators and administrators can see updates.' : 'The updates could not be read. Is the agent running?'; [checkBtn, secBtn, allBtn, autoBtn].forEach(function (b) { b.disabled = true; }); return; }
      showUpdates(j);
    });
  }
  function loadAuto() {
    return J.get('/api/v1/os/unattended').then(function (j) {
      if (!j || j.error) { autoSub.textContent = 'Unknown.'; autoBtn.disabled = true; return; }
      autoSub.textContent = j.enabled ? 'On: security updates are installed every day by unattended-upgrades.' : (j.installed ? 'Off.' : 'Off. Turning it on installs unattended-upgrades.');
      autoBtn.textContent = j.enabled ? 'Turn off' : 'Turn on';
      autoBtn.dataset.on = j.enabled ? '1' : '';
      autoBtn.disabled = false;
      adminOnly([autoBtn]);
    });
  }
  checkBtn.addEventListener('click', function () {
    if (busy) { return; }
    busy = true; checkBtn.disabled = true; updState.textContent = 'Reading the package lists…';
    J.post('/api/v1/os/updates/check').then(function (r) {
      if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start the check.'); }
      return pollJob(r.data.job);
    }).then(function (res) { busy = false; checkBtn.disabled = false; showUpdates(res); }, function (e) { busy = false; checkBtn.disabled = false; loadUpdates(); fail(e); });
  });
  function install(securityOnly) {
    updState.textContent = securityOnly ? 'Installing security updates. This can take several minutes…' : 'Installing all updates. This can take several minutes…';
    secBtn.disabled = allBtn.disabled = true;
    task('/api/v1/os/updates/apply', { security_only: securityOnly }, 'Installing updates changes the system. Enter a code to go on.').then(function (res) {
      J.toast(res.count ? res.count + ' packages updated.' : 'Nothing needed updating.');
      return loadUpdates();
    }).catch(function (e) { loadUpdates(); fail(e); });
  }
  secBtn.addEventListener('click', function () { install(true); });
  allBtn.addEventListener('click', function () { install(false); });
  autoBtn.addEventListener('click', function () {
    var on = !autoBtn.dataset.on;
    autoBtn.disabled = true; autoSub.textContent = on ? 'Turning on…' : 'Turning off…';
    task('/api/v1/os/unattended', { enabled: on }).then(function () { J.toast(on ? 'Automatic security updates are on.' : 'Automatic security updates are off.'); loadAuto(); }, function (e) { loadAuto(); fail(e); });
  });

  // ---- Swap, time zone, host name --------------------------------------------------
  var duo = el('div', 'jj-sh-duo');
  var swap = J.card('Swap', '');
  var swapState = el('div', 'jj-sh-state', 'Loading…');
  var swapRow = el('div', 'jj-frow');
  var swapLabel = el('label', 'jj-flabel', 'Swap file size'); swapLabel.htmlFor = 'jj-swapsize';
  var swapSel = el('select', 'field jj-sh-select'); swapSel.id = 'jj-swapsize';
  swapRow.appendChild(swapLabel); swapRow.appendChild(swapSel);
  var swapHint = el('div', 'jj-fhint', '');
  var swapMsg = el('div', 'jj-dmsg');
  var swapBtn = el('button', 'fm-btn fm-primary', 'Apply'); swapBtn.type = 'button';
  var swapActs = el('div', 'jj-sh-acts'); swapActs.appendChild(swapBtn);
  [swapState, swapRow, swapHint, swapMsg, swapActs].forEach(function (x) { swap.appendChild(x); });

  var host = J.card('Host name', '');
  var hostRow = el('div', 'jj-frow');
  var hostLabel = el('label', 'jj-flabel', 'Host name'); hostLabel.htmlFor = 'jj-hostname';
  var hostIn = el('input', 'field'); hostIn.id = 'jj-hostname'; hostIn.maxLength = 63; hostIn.spellcheck = false; hostIn.autocapitalize = 'none'; hostIn.autocomplete = 'off';
  hostRow.appendChild(hostLabel); hostRow.appendChild(hostIn);
  var hostHint = el('div', 'jj-fhint', 'Lower-case letters, digits and hyphens, for example web1 or web1.example.com. The 127.0.1.1 line of /etc/hosts follows when it has the usual layout.');
  var hostMsg = el('div', 'jj-dmsg');
  var hostBtn = el('button', 'fm-btn fm-primary', 'Save'); hostBtn.type = 'button';
  var hostActs = el('div', 'jj-sh-acts'); hostActs.appendChild(hostBtn);
  [hostRow, hostHint, hostMsg, hostActs].forEach(function (x) { host.appendChild(x); });

  var tz = J.card('Time zone', '');
  var tzRow = el('div', 'jj-frow');
  var tzLabel = el('label', 'jj-flabel', 'Time zone'); tzLabel.htmlFor = 'jj-tz';
  var tzIn = el('input', 'field'); tzIn.id = 'jj-tz'; tzIn.spellcheck = false; tzIn.autocomplete = 'off'; tzIn.setAttribute('list', 'jj-tzlist');
  var tzList = el('datalist'); tzList.id = 'jj-tzlist';
  tzRow.appendChild(tzLabel); tzRow.appendChild(tzIn); tzRow.appendChild(tzList);
  var tzHint = el('div', 'jj-fhint', 'Schedules such as the daily backup follow the server’s time zone. Type to search, for example Asia/Jakarta or UTC.');
  var tzMsg = el('div', 'jj-dmsg');
  var tzBtn = el('button', 'fm-btn fm-primary', 'Save'); tzBtn.type = 'button';
  var tzActs = el('div', 'jj-sh-acts'); tzActs.appendChild(tzBtn);
  [tzRow, tzHint, tzMsg, tzActs].forEach(function (x) { tz.appendChild(x); });

  duo.appendChild(swap); duo.appendChild(host); duo.appendChild(tz);
  var zones = [];

  function loadSystem() {
    return J.get('/api/v1/server/system').then(function (j) {
      if (!j) { return; }
      if (j.error) { swapState.textContent = j.error === 403 ? 'Only operators and administrators can see this.' : 'Could not be read. Is the agent running?'; [swapBtn, hostBtn, tzBtn].forEach(function (b) { b.disabled = true; }); return; }
      hostIn.value = j.hostname || '';
      tl.set('host', j.hostname || '–', (j.timezone || 'Time zone not set') + '.');
      tzIn.value = j.timezone || '';
      zones = j.timezones || [];
      tzList.textContent = '';
      zones.forEach(function (z) { var o = document.createElement('option'); o.value = z; tzList.appendChild(o); });
      var s = j.swap || { entries: [], foreign: [] };
      var total = (s.entries || []).reduce(function (a, e) { return a + e.size_kb; }, 0);
      tl.set('swap', total ? mb(Math.round(total / 1024)) : 'None', total ? 'In use on this server.' : 'This server has no swap.');
      swapState.textContent = total ? 'In use: ' + (s.entries || []).map(function (e) { return e.name + ' (' + mb(Math.round(e.size_kb / 1024)) + ')'; }).join(', ') + '.' : 'This server has no swap.';
      swapSel.textContent = '';
      var opts = [[0, 'No swap file']].concat((j.swap_sizes || []).map(function (n) { return [n, mb(n)]; }));
      opts.forEach(function (o) { var x = document.createElement('option'); x.value = o[0]; x.textContent = o[1]; swapSel.appendChild(x); });
      swapSel.value = String(s.ours ? s.ours_mb >= 255 ? nearest(s.ours_mb, j.swap_sizes || []) : 0 : 0);
      var foreign = (s.foreign || []).length > 0;
      swapHint.textContent = foreign ? 'This server already has swap that Josjis did not make (' + s.foreign.join(', ') + '). Change it outside the panel; a swap file can still be removed here.' :
        'The file is /swapfile-josjis. It is made only when ' + (j.swap_margin ? gb(j.swap_margin) : 'enough') + ' of disk stays free afterwards' + (j.disk_free ? ' (' + gb(j.disk_free) + ' free now)' : '') + '.';
      swapBtn.disabled = false; hostBtn.disabled = false; tzBtn.disabled = false;
      adminOnly([swapBtn], swapMsg); adminOnly([hostBtn], hostMsg); adminOnly([tzBtn], tzMsg);
    });
  }
  function nearest(v, sizes) { var best = sizes[0] || 0; sizes.forEach(function (s) { if (Math.abs(s - v) < Math.abs(best - v)) { best = s; } }); return best; }

  swapBtn.addEventListener('click', function () {
    var n = parseInt(swapSel.value, 10);
    swapBtn.disabled = true; swapMsg.textContent = n ? 'Making the swap file…' : 'Removing the swap file…';
    task('/api/v1/server/swap', { size_mb: n }).then(function (res) {
      swapMsg.textContent = '';
      J.toast(res.result === 'unchanged' ? 'Nothing to change.' : n ? 'Swap file of ' + mb(n) + ' is on.' : 'Swap file removed.');
      loadSystem();
    }, function (e) { swapMsg.textContent = ''; swapBtn.disabled = false; fail(e); });
  });
  hostBtn.addEventListener('click', function () {
    var v = hostIn.value.trim().toLowerCase();
    if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/.test(v) || v.length > 63) { hostMsg.textContent = 'Use lower-case letters, digits and hyphens, at most 63 characters.'; return; }
    hostMsg.textContent = ''; hostBtn.disabled = true;
    call('/api/v1/server/hostname', { hostname: v }).then(function (res) {
      hostBtn.disabled = false;
      J.toast('Host name set to ' + res.hostname + '.');
      hostMsg.textContent = res.hosts_note || '';
      loadSystem();
    }, function (e) { hostBtn.disabled = false; if (e.message !== 'Cancelled.') { hostMsg.textContent = e.message; } });
  });
  tzBtn.addEventListener('click', function () {
    var v = tzIn.value.trim();
    if (zones.indexOf(v) < 0) { tzMsg.textContent = 'Choose a time zone from the list.'; return; }
    tzMsg.textContent = ''; tzBtn.disabled = true;
    call('/api/v1/server/timezone', { timezone: v }).then(function (res) {
      tzBtn.disabled = false; J.toast('Time zone set to ' + res.timezone + '.');
    }, function (e) { tzBtn.disabled = false; if (e.message !== 'Cancelled.') { tzMsg.textContent = e.message; } });
  });

  // ---- SSH keys of the login account ------------------------------------------------
  var keys = J.card('SSH keys', '');
  var keysState = el('div', 'jj-fhint', 'Loading…');
  var keysList = el('div', 'jj-wplist jj-sh-pkgs');
  var keyRow = el('div', 'jj-frow');
  var keyLabel = el('label', 'jj-flabel', 'Add a public key'); keyLabel.htmlFor = 'jj-newkey';
  var keyIn = el('textarea', 'field jj-sh-keyin'); keyIn.id = 'jj-newkey'; keyIn.rows = 3; keyIn.spellcheck = false; keyIn.placeholder = 'ssh-ed25519 AAAA… you@laptop';
  keyRow.appendChild(keyLabel); keyRow.appendChild(keyIn);
  var keyMsg = el('div', 'jj-dmsg');
  var keyBtn = el('button', 'fm-btn fm-primary', 'Add key'); keyBtn.type = 'button';
  var keyActs = el('div', 'jj-sh-acts'); keyActs.appendChild(keyBtn);
  [keysState, keysList, keyRow, keyMsg, keyActs].forEach(function (x) { keys.appendChild(x); });

  function removeKey(k, count) {
    function go(confirmLast) {
      call('/api/v1/server/ssh-keys/remove', { fingerprint: k.fingerprint, confirm_last: confirmLast }).then(function () { J.toast('Key removed.'); loadKeys(); }, fail);
    }
    if (count > 1) {
      J.ask({ title: 'Remove this SSH key?', text: 'Whoever uses the key ' + (k.comment ? '(' + k.comment + ') ' : '') + 'can no longer sign in to this server with it.', confirm: 'Remove key', danger: true }).then(function (ok) { if (ok) { go(false); } });
      return;
    }
    J.modal('Remove the last key?', function (b, close) {
      b.appendChild(el('p', 'jj-dtext', 'Without it, nobody can sign in to this account with a key. Make sure you can still reach the server another way (a password, the provider’s console) before you go on.'));
      var yes = el('button', 'fm-btn fm-danger jj-addgo', 'Remove the last key'); yes.type = 'button';
      yes.addEventListener('click', function () { close(); go(true); });
      b.appendChild(yes);
    });
  }
  function loadKeys() {
    return J.get('/api/v1/server/ssh-keys').then(function (j) {
      if (!j) { return; }
      keysList.textContent = '';
      if (j.error) { keysState.textContent = j.error === 403 ? 'Only operators and administrators can see the keys.' : 'The keys could not be read (the server may have no login account with UID 1000).'; keyBtn.disabled = true; return; }
      keysState.textContent = 'Keys that may sign in as ' + j.account + ' (' + j.keys.length + ' of at most ' + j.max + ').';
      j.keys.forEach(function (k) {
        var r = el('div', 'jj-sh-pkg');
        var n = el('div', 'jj-compname2');
        n.appendChild(el('strong', '', (k.comment || 'No comment') + ' · ' + k.type.replace('ssh-', '') + (k.bits ? ' ' + k.bits : '')));
        n.appendChild(el('small', 'jj-sh-fp', k.fingerprint + (k.options ? ' · has options, kept as it is' : '')));
        r.appendChild(n);
        var rm = el('button', 'fm-btn fm-danger', 'Remove'); rm.type = 'button';
        rm.addEventListener('click', function () { removeKey(k, j.keys.length); });
        adminOnly([rm]);
        r.appendChild(rm);
        keysList.appendChild(r);
      });
      keyBtn.disabled = false;
      adminOnly([keyBtn], keyMsg);
    });
  }
  keyBtn.addEventListener('click', function () {
    var v = keyIn.value.trim();
    if (!v || /[\r\n]/.test(v)) { keyMsg.textContent = 'Paste one public key on one line.'; return; }
    keyMsg.textContent = ''; keyBtn.disabled = true;
    call('/api/v1/server/ssh-keys', { key: v }).then(function () {
      keyBtn.disabled = false; keyIn.value = ''; J.toast('Key added.'); loadKeys();
    }, function (e) { keyBtn.disabled = false; if (e.message !== 'Cancelled.') { keyMsg.textContent = e.message; } });
  });

  // ---- Auto-heal ---------------------------------------------------------------------
  var heal = J.card('Auto-heal', 'Restart a service that stopped');
  var healNote = el('p', 'jj-fhint', 'Off for every service until you turn it on. Once a minute the panel checks the services you turned on; one that is stopped or failed is restarted, at most 3 times in 15 minutes with a growing pause. Then it stops and sends the service.heal_failed alert. It never edits configuration, and every attempt is written to the audit log. A service you stop on purpose will be started again while its rule is on: press Pause for it first. A paused service is left alone until you resume it or start it again from the panel. Nothing is restarted while a package install or removal is running.');
  var healMsg = el('div', 'jj-dmsg'); healMsg.setAttribute('role', 'alert');
  var healList = el('div', 'jj-wplist jj-sh-pkgs');
  var healRows = [];
  [healNote, healList, healMsg].forEach(function (x) { heal.appendChild(x); });
  function healSave(rows, who, on) {
    var m = {};
    rows.forEach(function (r) { if (r.enabled) { m[r.service] = true; } });
    if (on) { m[who] = true; } else { delete m[who]; }
    return fetch('/api/v1/autoheal', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify({ services: m }) })
      .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }
  function loadHeal() {
    return J.get('/api/v1/autoheal').then(function (j) {
      if (!j) { return; }
      healList.textContent = '';
      if (j.error) { healMsg.textContent = j.error === 403 ? 'Only operators and administrators can see this.' : 'Auto-heal could not be read. Is the agent running?'; return; }
      healRows = j.services.filter(function (r) { return r.installed; });
      (function () { var on = healRows.filter(function (r) { return r.enabled; }).length, bad = healRows.filter(function (r) { return r.enabled && (r.down || r.gave_up); }).length; tl.set('heal', on + ' / ' + healRows.length, bad ? bad + ' service(s) down now.' : (on ? 'Watching these services.' : 'Off for every service.'), bad ? 'orange' : 'dark'); })();
      if (!healRows.length) { healList.appendChild(el('div', 'jj-fhint', 'No service that auto-heal covers is installed.')); return; }
      healRows.forEach(function (r) {
        var line = el('div', 'jj-sh-pkg');
        var n = el('div', 'jj-compname2');
        n.appendChild(el('strong', '', r.service));
        var sub = r.enabled ? 'On.' : 'Off.';
        if (r.paused) { sub = (r.enabled ? 'On, but paused' : 'Off, and paused') + ': it is in maintenance and will not be restarted.'; }
        else if (r.enabled && r.gave_up) { sub = 'On, but it gave up after ' + j.max_attempts + ' restarts; the service is still down.'; }
        else if (r.enabled && r.down) { sub = 'On. Down now; restart attempts so far: ' + r.attempts + '.'; }
        else if (r.enabled && r.last_result) { sub = 'On. Last restart attempt ' + (r.last_result === 'ok' ? 'went through' : 'failed') + '.'; }
        n.appendChild(el('small', '', sub));
        line.appendChild(n);
        var b = el('button', 'fm-btn' + (r.enabled ? '' : ' fm-primary'), r.enabled ? 'Turn off' : 'Turn on'); b.type = 'button';
        b.disabled = role !== 'admin';
        b.addEventListener('click', function () {
          b.disabled = true; healMsg.textContent = '';
          healSave(healRows, r.service, !r.enabled).then(function (x) {
            if (x.status !== 200) { healMsg.textContent = (x.data && x.data.error) || 'Could not save.'; b.disabled = false; return; }
            J.toast('Auto-heal for ' + r.service + (r.enabled ? ' is off.' : ' is on.'));
            loadHeal();
          });
        });
        var pb = el('button', 'fm-btn', r.paused ? 'Resume' : 'Pause'); pb.type = 'button';
        pb.disabled = role !== 'admin';
        pb.addEventListener('click', function () {
          pb.disabled = true; healMsg.textContent = '';
          fetch('/api/v1/autoheal/pause', { method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' }, body: JSON.stringify({ service: r.service, paused: !r.paused }) })
            .then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); })
            .then(function (x) {
              if (x.status !== 200) { healMsg.textContent = (x.data && x.data.error) || 'Could not save.'; pb.disabled = false; return; }
              J.toast(r.service + (r.paused ? ' is watched again.' : ' is paused for maintenance.'));
              loadHeal();
            });
        });
        line.appendChild(pb);
        line.appendChild(b);
        healList.appendChild(line);
      });
      if (role !== 'admin') { healMsg.textContent = 'Only administrators can change this.'; }
    });
  }

  box.appendChild(tl);
  box.appendChild(upd);
  box.appendChild(duo);
  box.appendChild(heal);
  box.appendChild(keys);
  J.get('/api/v1/me').then(function (me) {
    role = me && me.user ? me.user.role : '';
    loadUpdates(); loadAuto(); loadSystem(); loadKeys(); loadHeal();
  });
})();
