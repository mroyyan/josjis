(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }

  var COLUMNS = [
    { title: 'Web server', ids: ['caddy', 'nginx', 'apache'], single: true },
    { title: 'Runtime and tools', ids: ['golang', 'nodejs', 'php', 'git', 'docker', 'certbot', 'nftables', 'crowdsec'], single: false },
    { title: 'Database', ids: ['postgresql', 'mariadb', 'redis'], single: false }
  ];
  var comps = {}, est = {}, chosen = {}, ram = 512;

  function load() {
    return Promise.all([J.get('/api/v1/components'), J.get('/api/v1/tuning')]).then(function (r) {
      if (!r[0] || !r[1]) { return; }
      if (r[0].error || r[1].error) { say('Could not read the server. Is the agent running?', true); return; }
      r[0].components.forEach(function (c) { comps[c.id] = c; });
      est = r[1].estimates || {};
      ram = r[1].ram_mb;
      document.getElementById('profile').textContent = r[1].profile.charAt(0).toUpperCase() + r[1].profile.slice(1);
      document.getElementById('budget-title').textContent = 'MEMORY BUDGET · ' + ram + ' MB SERVER';
      render();
    });
  }

  // Which web server to suggest. Nginx is the lightest; Caddy is the simplest
  // because it gets HTTPS certificates by itself. On a small server the
  // memory difference matters more, so the suggestion follows the RAM.
  function webHint(ramMB, e) {
    var less = Math.max(0, (e.caddy || 0) - (e.nginx || 0));
    if (ramMB < 1024) {
      return { suggest: 'nginx', text: 'Suggested here: Nginx, about ' + less + ' MB lighter than Caddy. HTTPS for Nginx needs certbot, which you install from Components.' };
    }
    return { suggest: '', text: 'Caddy is the simplest: it gets HTTPS certificates by itself. Nginx is the lightest, about ' + less + ' MB less.' };
  }

  function mbText(id) { var n = est[id] || 0; return n ? '~' + n + ' MB' : 'per app'; }

  function render() {
    var cols = document.getElementById('cols');
    cols.textContent = '';
    COLUMNS.forEach(function (col) {
      var box = J.el('div', 'u1ata8zq');
      box.appendChild(J.el('div', 'd ucgsrq4', col.title));
      var hint = col.single && col.ids.indexOf('nginx') >= 0 ? webHint(ram, est) : null;
      if (hint) { box.appendChild(J.el('div', 'm uqeglbo', hint.text)); }
      col.ids.filter(function (id) { return comps[id]; }).forEach(function (id) {
        var c = comps[id];
        var on = c.installed || chosen[id];
        var b = J.el('button', on ? 'udsgktp' : 'u1vittb4');
        b.type = 'button';
        var t = J.el('span', 'uckcaff');
        var nm = J.el('span', 'u1d4htkl', c.name);
        if (c.desc) { nm.title = c.desc; }
        t.appendChild(nm);
        t.appendChild(J.el('span', 'm uqeglbo', mbText(id)));
        b.appendChild(t);
        b.appendChild(J.el('span', on ? 'u1dejtdp' : 'u1epu5d0', c.installed ? 'Installed' : chosen[id] ? 'Selected' : (hint && hint.suggest === id ? 'Suggested' : 'Install')));
        b.disabled = c.installed;
        b.addEventListener('click', function () {
          if (chosen[id]) { delete chosen[id]; } else {
            if (col.single) { col.ids.forEach(function (o) { delete chosen[o]; }); }
            chosen[id] = true;
          }
          render();
        });
        box.appendChild(b);
      });
      cols.appendChild(box);
    });
    budget();
  }

  function budget() {
    var rows = document.getElementById('rows');
    rows.textContent = '';
    var base = 45, used = base;
    function row(label, mb) {
      var r = J.el('div', 'u1q9y9yu');
      r.appendChild(J.el('span', 'uckcaff', label));
      r.appendChild(J.el('span', 'm uwlz5o7', '~' + mb + ' MB'));
      rows.appendChild(r);
    }
    row('Panel and agent', base);
    Object.keys(comps).forEach(function (id) {
      if ((comps[id].installed || chosen[id]) && (est[id] || 0) > 0) { row(comps[id].name, est[id]); used += est[id]; }
    });
    row('Free for your apps', Math.max(0, ram - used - 80));
    document.getElementById('used').textContent = String(used);
    var bar = document.getElementById('bar');
    bar.textContent = '';
    var seg = J.el('span', 'ui82955');
    seg.style.width = Math.min(100, Math.round(100 * used / ram)) + '%';
    bar.appendChild(seg);
  }

  function code() { var c = window.prompt('Enter the current code from your authenticator app:'); return c ? c.trim() : ''; }

  function reauth() {
    var c = code();
    if (!c) { return Promise.reject(new Error('Cancelled.')); }
    return J.post('/api/v1/auth/reauth', { code: c }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }

  function waitJob(id) {
    return new Promise(function (resolve, reject) {
      (function tick() {
        J.get('/api/v1/jobs/' + id).then(function (j) {
          if (j && j.state === 'running') { setTimeout(tick, 2000); return; }
          if (j && j.state === 'ok') { resolve(); } else { reject(new Error((j && j.error) || 'The task did not finish.')); }
        });
      })();
    });
  }

  function installOne(id) {
    say('Installing ' + comps[id].name + '...');
    return J.post('/api/v1/components/' + id + '/install').then(function (r) {
      if (r.status === 403 && r.data.code === 'reauth_required') { return reauth().then(function () { return installOne(id); }); }
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start the installation.'); }
      return waitJob(r.data.job);
    }).then(function () {
      if (id === 'mariadb' || id === 'postgresql' || id === 'redis') {
        say('Tuning ' + comps[id].name + ' for this server...');
        return J.post('/api/v1/tuning/' + id + '/apply').then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Tuning failed.'); }
        });
      }
    });
  }

  // The two steps in the header show where you are: choosing, then installing.
  function step(n) {
    var st = document.querySelectorAll('nav[aria-label="Setup steps"] span');
    if (st.length !== 2) { return; }
    st[0].className = n === 1 ? 'u172j2rp' : 'u1v8y42p';
    st[1].className = n === 2 ? 'u172j2rp' : 'u1v8y42p';
    st[n - 1].setAttribute('aria-current', 'step');
    st[2 - n].removeAttribute('aria-current');
  }

  document.getElementById('install').addEventListener('click', function () {
    var ids = Object.keys(chosen);
    if (!ids.length) { say('Choose something to install first.', true); return; }
    var btn = this;
    btn.disabled = true;
    step(2);
    ids.reduce(function (p, id) { return p.then(function () { return installOne(id); }); }, Promise.resolve())
      .then(function () { chosen = {}; say('Done. Everything you chose is installed and tuned.'); return load(); })
      .catch(function (e) { say(e.message, true); })
      .then(function () { btn.disabled = false; step(1); });
  });

  load();
})();
