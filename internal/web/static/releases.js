// "Release mode" on the Deployments page of a PHP site (docs/php-deploy-design.md,
// phase 1): a new or empty PHP site can take builds from CI and Git deploys into
// read-only releases, with its data in data/. A PHP site in the old layout gets
// a short explanation and, when it is empty, the button that turns it on.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)\/deployments$/.exec(window.location.pathname);
  var col = document.querySelector('.u18p3o6');
  if (!m || !col) { return; }
  var site = decodeURIComponent(m[1]);
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  var host = el('div', 'jj-releases');
  host.id = 'releases-mode';

  var PRESETS = [['laravel', 'Laravel'], ['front-controller', 'Front controller (Symfony and most frameworks)'], ['plain', 'Plain PHP']];

  function send(body) {
    return J.withCode(function () {
      return fetch(base + '/releases', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: JSON.stringify(body)
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }

  function linesOf(text) {
    return text.split(/[\n,]/).map(function (s) { return s.trim(); }).filter(function (s) { return s !== ''; });
  }

  // The settings dialog: turning release mode on (preset, web folder) or, once
  // on, the persistent paths and the health path.
  function settings(info) {
    var on = info.releases, live = !!info.release;
    J.modal(on ? 'Release settings' : 'Use releases for ' + site, function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'The code of this site will come only from deploys: a build from CI (an artifact key) or a Git branch with vendor/ committed. ' +
        'Each release is read-only. What the site writes lives in data/ and is linked into every release. Nothing from a build runs on the server: no composer, no npm, no migrations.'));
      var preset = el('select', 'field'); preset.setAttribute('aria-label', 'Preset');
      PRESETS.forEach(function (p) { var o = el('option', '', p[1]); o.value = p[0]; preset.appendChild(o); });
      preset.value = info.preset || 'plain';
      preset.disabled = live;
      var web = el('select', 'field'); web.setAttribute('aria-label', 'Web folder');
      [['public', 'public/ of each release (recommended)'], ['', 'The release itself (everything in it can be requested, except dotfiles)']].forEach(function (p) {
        var o = el('option', '', p[1]); o.value = p[0]; web.appendChild(o);
      });
      web.value = on ? (info.web_dir || '') : (info.preset === 'plain' ? '' : 'public');
      web.disabled = live;
      function sync() {
        var d = info.presets[preset.value] || {};
        if (preset.value === 'laravel') { web.value = 'public'; web.disabled = true; } else { web.disabled = live; }
        own.textContent = 'Linked from data/ for this preset: ' + ((d.links || []).join(', ') || 'nothing') +
          '. Kept writable in each release: ' + ((d.writable || []).join(', ') || 'nothing') + '.' + ((d.needs || []).length ? ' A release must hold ' + d.needs.join(', ') + '.' : '');
      }
      body.appendChild(el('label', 'jj-flabel', 'Preset')); body.appendChild(preset);
      body.appendChild(el('label', 'jj-flabel', 'Web folder')); body.appendChild(web);
      var own = el('p', 'jj-dtext');
      body.appendChild(own);
      var extras = el('textarea', 'field'); extras.rows = 3; extras.setAttribute('aria-label', 'More persistent paths');
      extras.placeholder = 'More persistent paths, one per line (at most ' + info.max_extra_links + '), for example public/uploads';
      var mine = (info.links || []).filter(function (l) { var d = (info.presets[info.preset] || {}).links || []; return d.indexOf(l) < 0; });
      extras.value = on ? mine.join('\n') : '';
      body.appendChild(el('label', 'jj-flabel', 'More persistent paths')); body.appendChild(extras);
      var health = el('input', 'field'); health.placeholder = 'Health check path, for example /up (default /)'; health.value = info.health_path || ''; health.setAttribute('aria-label', 'Health check path');
      body.appendChild(el('label', 'jj-flabel', 'Health check path')); body.appendChild(health);
      body.appendChild(el('p', 'jj-dtext', 'After each switch the panel asks the site for this path through the web server. A 500 or no answer puts the previous release back. A password, an address rule or a redirect answers before your code, so the check passes but says it did not reach it.'));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      preset.addEventListener('change', sync); sync();
      var go = el('button', 'fm-btn fm-primary jj-addgo', on ? 'Save' : 'Use releases'); go.type = 'button';
      go.addEventListener('click', function () {
        var req = { enabled: true, links: linesOf(extras.value), health_path: health.value.trim() };
        if (!live) { req.preset = preset.value; req.web_dir = web.value; }
        go.disabled = true; msg.textContent = '';
        send(req).then(function (r) {
          go.disabled = false;
          if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
          close();
          if (r.data.warning) { J.toast(r.data.warning); }
          window.location.reload();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
      if (on && !live) {
        var off = el('button', 'fm-btn', 'Turn release mode off'); off.type = 'button';
        off.addEventListener('click', function () {
          send({ enabled: false }).then(function (r) {
            if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not turn it off.'); }
            close(); window.location.reload();
          }).catch(function (e) { msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
        });
        body.appendChild(off);
      }
    });
  }

  function draw(info) {
    host.textContent = '';
    var c = J.card('Release mode', info.releases ? 'Code comes from deploys' : 'Off');
    if (!info.releases) {
      document.body.classList.add('jj-php-norel');
      c.appendChild(el('p', 'jj-act-sub', 'This PHP site keeps its code in public/, changed with SFTP or the file manager. In release mode its code comes only from deploys (a build from CI or a Git branch with vendor/ committed), each release is read-only, the previous one is kept for rollback, and what the site writes lives in data/. ' +
        'Release mode is for new or empty sites; staging, previews, site sync, moving to another server, WordPress tools and one-click installs are not available for it yet.'));
      if (info.can_enable) {
        var b = el('button', 'fm-btn fm-primary', 'Use releases'); b.type = 'button';
        b.addEventListener('click', function () { settings(info); });
        c.appendChild(b);
      } else {
        c.appendChild(el('p', 'jj-act-sub', 'It cannot be turned on for this site: ' + info.why_not + '.'));
      }
      host.appendChild(c);
      return;
    }
    var dl = el('dl', 'jj-dl');
    function row(k, v) { dl.appendChild(el('dt', '', k)); dl.appendChild(el('dd', '', v)); }
    var p = info.presets[info.preset] || {};
    row('Preset', (PRESETS.filter(function (x) { return x[0] === info.preset; })[0] || [0, info.preset])[1]);
    row('Web folder', info.web_dir ? info.web_dir + '/ of the live release' : 'the release itself');
    row('Linked from data/', (info.links || []).join(', ') || 'nothing');
    row('Writable in each release', (p.writable || []).join(', ') || 'nothing');
    row('Health check', info.health_path || '/');
    row('Live release', info.release || 'none yet (the placeholder page answers)');
    c.appendChild(dl);
    c.appendChild(el('p', 'jj-act-sub', 'Nothing from a build runs on the server, so database migrations do not run by themselves. Run them yourself after a deploy that needs them, ' +
      'for example with a task on artisan (migrate --force) from the Tasks tab. With deploy-on-push, a pushed release that needs a migration runs on the old schema until someone runs it. A rollback puts code back, never the database.'));
    c.appendChild(el('p', 'jj-act-sub', 'Write .env (Laravel) or .env.local (Symfony) in data/ with the file manager; SFTP accounts land in data/ too. A build must leave out .git and the persistent paths (tar --exclude=./storage --exclude=./.env).'));
    var b2 = el('button', 'fm-btn', 'Change settings'); b2.type = 'button';
    b2.addEventListener('click', function () { settings(info); });
    c.appendChild(b2);
    host.appendChild(c);
  }

  fetch('/api/v1/sites', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (j) {
    var s = j && (j.sites || []).filter(function (x) { return x.domain === site; })[0];
    if (!s || s.kind !== 'php') { return; }
    col.insertBefore(host, col.firstChild);
    return J.get(base + '/releases').then(function (info) {
      if (!info || info.error) { host.textContent = ''; return; }
      draw(info);
    });
  }).catch(fail);
})();
