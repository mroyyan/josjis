// Copy of a website on another server, shown under the site's Overview: where
// it goes, how often, what the last run did and which releases the other server
// holds. One way only; the copy is read-only there and checked with hashes.
(function () {
  'use strict';
  var J = window.JJ;
  var m = /^\/sites\/([^/]+)$/.exec(window.location.pathname);
  var ov = document.getElementById('overview');
  if (!m || m[1] === 'new' || !ov) { return; }
  var site = decodeURIComponent(m[1]);
  var path = '/api/v1/sites/' + encodeURIComponent(site) + '/sync';
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var host = document.getElementById('sitesync');
  if (!host) {
    host = el('div', 'jj-ov jj-sitesync');
    host.id = 'sitesync';
    host.setAttribute('data-jj-page', '');
    ov.parentNode.insertBefore(host, ov.nextSibling);
  }
  var busy = '';

  function send(method, body) {
    return J.withCode(function () {
      return fetch(path + (method === 'DELETE' ? '/copy' : ''), {
        method: method, credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
        body: body ? JSON.stringify(body) : undefined
      }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
    });
  }
  function sizeText(n) { return !n ? '0 B' : n < 1048576 ? Math.max(1, Math.round(n / 1024)) + ' KB' : n < 1073741824 ? (n / 1048576).toFixed(1) + ' MB' : (n / 1073741824).toFixed(2) + ' GB'; }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  function lastRun(c, last) {
    if (!last) { c.appendChild(el('div', 'jj-act-sub', 'No copy has been made yet.')); return; }
    var line = el('div', 'jj-scanlast');
    line.appendChild(el('span', 'jj-dstate jj-dstate-' + (last.ok ? 'on' : 'off'), last.ok ? 'Verified' : 'Failed'));
    line.appendChild(el('small', '', new Date(last.at * 1000).toLocaleString() + (last.manual ? ' · started by hand' : ' · scheduled') + ' · to ' + last.target));
    c.appendChild(line);
    if (last.ok) {
      c.appendChild(el('div', 'jj-act-sub', last.files + ' files, ' + sizeText(last.bytes) + ', every file checked against the hashes made here' + (last.uploads ? ', uploads included' : ', uploads left out') + (last.skipped ? '; ' + last.skipped + ' link(s) were not copied' : '') + '.'));
    } else {
      c.appendChild(el('div', 'jj-act-sub', last.error || 'The copy did not finish.'));
    }
  }

  function releases(c, copy, err) {
    if (err) { c.appendChild(el('div', 'jj-act-sub', err)); return; }
    if (!copy || !copy.releases || !copy.releases.length) { c.appendChild(el('div', 'jj-act-sub', 'The other server holds no copy yet.')); return; }
    copy.releases.forEach(function (r) {
      var row = el('div', 'jj-wptask');
      // The agent's list says "count" (a real server showed "undefined files").
      row.textContent = r.id + (r.current ? ' (current)' : '') + ' · ' + r.count + ' files · ' + sizeText(r.bytes) + (r.uploads ? ' · with uploads' : '') +
        (r.skipped ? ' · ' + r.skipped + ' links skipped' : '') + (r.live ? ' · the site served ' + r.live : '');
      c.appendChild(row);
    });
    c.appendChild(el('div', 'jj-act-sub', 'The newest three are kept, in a folder only root can read on that server. The copy is not served as a site; to use it, restore it into a site there.'));
  }

  function draw(j) {
    host.textContent = '';
    var p = j.plan;
    var c = J.card('Copy to another server', 'One way, read-only on the other server, checked with hashes');
    if (!j.servers.length) {
      c.appendChild(el('div', 'jj-act-sub', 'Add a second server first (Remote servers in the side menu), then choose it here.'));
      host.appendChild(c);
      return;
    }
    function row(label, node) { var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(node); c.appendChild(r); return r; }
    var onHost = el('div', 'scopes');
    var on = J.select(onHost, { options: [{ value: 'on', label: 'On' }, { value: 'off', label: 'Off (only when I press Copy now)' }], value: p.enabled ? 'on' : 'off', label: 'Schedule' });
    row('Schedule', onHost);
    var toHost = el('div', 'scopes');
    var to = J.select(toHost, { options: j.servers.map(function (s) { return { value: s, label: s }; }), value: p.target && j.servers.indexOf(p.target) >= 0 ? p.target : j.servers[0], label: 'Server' });
    row('Copy to', toHost);
    var evHost = el('div', 'scopes');
    var ev = J.select(evHost, { options: [{ value: '1', label: 'Every hour' }, { value: '6', label: 'Every 6 hours' }, { value: '12', label: 'Every 12 hours' }, { value: '24', label: 'Every day' }], value: String(p.every_hours || 24), label: 'How often' });
    row('How often', evHost);
    var upHost = el('div', 'scopes');
    var up = J.select(upHost, { options: [{ value: 'no', label: 'Leave uploads out (code and settings only)' }, { value: 'yes', label: 'Include uploads (can be large)' }], value: p.uploads ? 'yes' : 'no', label: 'Uploads' });
    row('Uploads', upHost);
    c.appendChild(el('div', 'jj-act-sub', 'Files are read as the site’s own user in a sandbox. Databases are not copied by this: use PostgreSQL replication for those. Both steps ask for your authenticator code.'));
    if (busy) { c.appendChild(el('div', 'jj-wptask', busy)); }
    var acts = el('div', 'jj-wptools jj-hooktools');
    var save = el('button', 'fm-btn fm-primary', 'Save');
    save.type = 'button';
    save.addEventListener('click', function () {
      save.disabled = true;
      send('PUT', { enabled: on.value() === 'on', target: to.value(), uploads: up.value() === 'yes', every_hours: parseInt(ev.value(), 10) }).then(function (r) {
        save.disabled = false;
        if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not save.'); }
        J.toast('Saved.'); load();
      }).catch(function (e) { save.disabled = false; fail(e); });
    });
    var run = el('button', 'fm-btn', 'Copy now');
    run.type = 'button'; run.disabled = !!busy || !p.target;
    run.title = p.target ? '' : 'Save a server first';
    run.addEventListener('click', function () {
      run.disabled = true;
      J.withCode(function () { return J.post(path + '/run', {}); }).then(function (r) {
        if (r.status !== 202) { throw new Error((r.data && r.data.error) || 'Could not start.'); }
        busy = 'Copying to ' + p.target + '…'; draw(j); poll(r.data.job);
      }).catch(function (e) { run.disabled = false; fail(e); });
    });
    acts.appendChild(save); acts.appendChild(run);
    if (j.copy && j.copy.releases && j.copy.releases.length) {
      var del = el('button', 'fm-btn fm-danger', 'Delete the copy there');
      del.type = 'button';
      del.addEventListener('click', function () {
        J.modal('Delete the copy on ' + p.target + '?', function (body, close) {
          body.appendChild(el('p', 'jj-dtext', 'Every kept release of ' + site + ' on that server is deleted. This site is not touched.'));
          var go = el('button', 'fm-btn jj-addgo fm-danger', 'Delete the copy');
          go.type = 'button';
          go.addEventListener('click', function () {
            go.disabled = true;
            send('DELETE').then(function (r) {
              if (r.status !== 200) { throw new Error((r.data && r.data.error) || 'Could not delete.'); }
              close(); J.toast('Deleted.'); load();
            }).catch(function (e) { go.disabled = false; fail(e); });
          });
          body.appendChild(go);
        });
      });
      acts.appendChild(del);
    }
    c.appendChild(acts);
    host.appendChild(c);
    var lc = J.card('Last copy');
    lastRun(lc, j.last);
    host.appendChild(lc);
    var rc = J.card('Held on ' + (p.target || 'the other server'));
    releases(rc, j.copy, j.copy_error);
    host.appendChild(rc);
  }

  function poll(id) {
    J.get('/api/v1/jobs/' + id).then(function (r) {
      if (r && r.state === 'running') { setTimeout(function () { poll(id); }, 2500); return; }
      busy = '';
      if (r && r.state === 'ok') { J.toast('Copied and verified.'); } else { J.toast((r && r.error) || 'The copy did not finish.', true); }
      load();
    });
  }

  function load() {
    return J.get(path).then(function (j) {
      if (!j || j.error) { host.textContent = ''; return; }
      draw(j);
    });
  }
  // Only sites that have files of their own can be copied.
  J.get('/api/v1/sites').then(function (l) {
    var s = l && l.sites && l.sites.filter(function (x) { return x.domain === site; })[0];
    if (s && (s.kind === 'php' || s.kind === 'static' || s.kind === 'app')) { load(); }
  });
})();
