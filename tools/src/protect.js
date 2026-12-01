(function () {
  'use strict';
  var J = window.JJ;
  var site = decodeURIComponent((location.pathname.match(/^\/sites\/([^/]+)\/protect$/) || [])[1] || '');
  var base = '/api/v1/sites/' + encodeURIComponent(site);
  var list = document.getElementById('list');
  var task = document.getElementById('task');
  document.getElementById('site').textContent = site;
  var current = null, picks = {};

  var OPTIONS = {
    isolation: {
      title: 'PHP isolation',
      help: 'Shared pool: light, one PHP-FPM for all sites, each site as its own user. Private service: this site gets its own PHP service that cannot see any other site, at the cost of some memory.',
      options: [{ value: 'pool', label: 'Shared pool (light)' }, { value: 'service', label: 'Private service (strongest)' }]
    },
    exec: {
      title: 'Shell commands from PHP',
      help: 'Blocked: exec, system, shell_exec and similar do not work, which stops most webshells. Allow only if a plugin of yours truly needs them.',
      options: [{ value: 'blocked', label: 'Blocked (recommended)' }, { value: 'allowed', label: 'Allowed' }]
    },
    egress: {
      title: 'Outgoing network',
      help: 'Block mail: the site cannot send email directly, which stops it being used for spam. Web and DNS only: it can reach nothing else. Needs nftables from Components.',
      options: [{ value: 'smtp', label: 'Block outgoing mail' }, { value: 'strict', label: 'Web and DNS only' }, { value: 'off', label: 'No limits' }]
    }
  };

  function panel(title, lines, footer) {
    task.textContent = '';
    var head = J.el('div', 'uuemq1v');
    var box = J.el('div', 'uckcaff');
    box.appendChild(J.el('div', 'u1yk2lxh', 'PROTECTION'));
    box.appendChild(J.el('div', 'd u1rh9y8z', title));
    head.appendChild(box);
    task.appendChild(head);
    var body = J.el('div', 'm u1f4p4bc');
    lines.forEach(function (l) { body.appendChild(J.el('div', 'info', l)); });
    task.appendChild(body);
    if (footer) { task.appendChild(footer); }
  }

  function row(key, value) {
    var o = OPTIONS[key];
    var r = J.el('div', 'uxxsd35 protrow');
    var who = J.el('div', 'udrcskk');
    who.appendChild(J.el('div', 'u1iedg5n', o.title));
    r.appendChild(who);
    var host = J.el('div', 'protpick');
    r.appendChild(host);
    picks[key] = J.select(host, { options: o.options, value: value, label: o.title });
    r.addEventListener('mouseenter', function () { panel(o.title, [o.help], foot()); });
    return r;
  }

  function foot() {
    var f = J.el('form', 'u1cxzyxz');
    f.appendChild(J.el('span', 'uc0ikkh', 'Enter the current code from your authenticator app to apply.'));
    var input = J.el('input', 'codein');
    input.inputMode = 'numeric'; input.autocomplete = 'one-time-code'; input.maxLength = 8; input.placeholder = '000000';
    input.setAttribute('aria-label', 'Authenticator code');
    var go = J.el('button', 'ufhhxny', 'Apply');
    go.type = 'submit';
    f.appendChild(input); f.appendChild(go);
    f.addEventListener('submit', function (e) {
      e.preventDefault();
      go.disabled = true;
      J.post('/api/v1/auth/reauth', { code: input.value.trim() }).then(function (r) {
        if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
        return J.post(base + '/options', {
          isolation: picks.isolation ? picks.isolation.value() : '',
          allow_exec: picks.exec ? picks.exec.value() === 'allowed' : false,
          egress: picks.egress ? picks.egress.value() : ''
        });
      }).then(function (r) {
        if (r.status !== 200) { throw new Error(r.data.error || 'Could not apply the changes.'); }
        panel('Applied', ['The site now uses these settings.', r.data.egress_enforced === false ? 'The network limit is saved but not enforced yet: install nftables from Components.' : ''], null);
        return load();
      }).catch(function (e) { panel('Not applied', [e.message], foot()); });
    });
    return f;
  }

  function load() {
    return J.get('/api/v1/sites').then(function (j) {
      if (!j) { return; }
      list.textContent = '';
      var s = ((j.sites || []).filter(function (x) { return x.domain === site; }))[0];
      if (!s) { list.appendChild(J.el('div', 'u1qazhe3 empty', 'No such website.')); return; }
      current = s;
      document.getElementById('state').textContent = s.kind === 'php' ? 'PHP site' : s.kind === 'app' ? 'App' : 'Static';
      picks = {};
      if (s.kind === 'php') {
        list.appendChild(row('isolation', s.isolation || 'pool'));
        list.appendChild(row('exec', s.allow_exec ? 'allowed' : 'blocked'));
      }
      if (s.kind === 'php' || s.kind === 'app') { list.appendChild(row('egress', s.egress || 'smtp')); }
      if (!Object.keys(picks).length) { list.appendChild(J.el('div', 'u1qazhe3 empty', 'Static sites run no code, so there is nothing to contain.')); }
      panel('Hover a setting', ['Each setting limits what a hacked site could do to the rest of the server.', 'Nothing here is installed for you; options that need a package say so.'], Object.keys(picks).length ? foot() : null);
    });
  }

  load();
})();
