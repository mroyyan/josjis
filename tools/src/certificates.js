// Certificates: every site's certificate and when it expires, a certificate of
// your own for a site, and the Cloudflare token for wildcard certificates.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('certs');
  if (!box) { return; }
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  var data = null;

  var SOURCE = { letsencrypt: 'Let’s Encrypt', custom: 'Uploaded', caddy: 'Caddy' };
  var STATUS = {
    ok: ['OK', 'jj-chk-ok'], expiring: ['Expires soon', 'jj-chk-warn'], expired: ['Expired', 'jj-chk-bad'],
    missing: ['Not found', 'jj-chk-warn'], unreadable: ['Unreadable', 'jj-chk-warn'],
    managed: ['Managed by Caddy', 'jj-chk-info'], none: ['No HTTPS', 'jj-chk-info']
  };

  function day(ts) { return new Date(ts * 1000).toISOString().slice(0, 10); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }
  function send(method, path, body) {
    return fetch(path, {
      method: method, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': J.csrf(), 'X-Requested-With': 'josjis' },
      body: body ? JSON.stringify(body) : undefined
    }).then(function (x) { return x.json().catch(function () { return {}; }).then(function (d) { return { status: x.status, data: d }; }); });
  }

  // ---- Upload a certificate of your own --------------------------------------
  function uploadDialog(c) {
    J.modal('Your own certificate', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'For ' + c.domain + '. Paste the certificate chain (the site’s certificate first, then the ones that signed it, up to five) and its private key, in PEM. The key must not have a passphrase. It must cover ' + c.domain + ' and every alias and redirect name of the site.'));
      function area(label, hint) {
        var t = el('textarea', 'field jj-textarea jj-certarea'); t.rows = 6; t.spellcheck = false; t.autocapitalize = 'none'; t.autocomplete = 'off';
        var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', label)); r.appendChild(t);
        var pick = el('input', 'jj-certfile'); pick.type = 'file'; pick.accept = '.pem,.crt,.cer,.key,text/plain';
        pick.addEventListener('change', function () {
          var f = pick.files && pick.files[0];
          if (!f) { return; }
          if (f.size > 64 * 1024) { J.toast('That file is too large for a certificate or key.', true); return; }
          var rd = new FileReader();
          rd.onload = function () { t.value = String(rd.result || ''); pick.value = ''; };
          rd.readAsText(f);
        });
        r.appendChild(pick);
        r.appendChild(el('div', 'jj-fhint', hint));
        body.appendChild(r);
        return t;
      }
      var cert = area('Certificate chain', 'BEGIN CERTIFICATE blocks only. Or choose a file.');
      var key = area('Private key', 'BEGIN PRIVATE KEY, RSA PRIVATE KEY or EC PRIVATE KEY. It is sent once to this server and stored readable by root only; it is never shown again.');
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Install certificate'); go.type = 'button';
      go.addEventListener('click', function () {
        if (!cert.value.trim() || !key.value.trim()) { msg.textContent = 'Paste both the certificate and the key.'; return; }
        go.disabled = true; msg.textContent = 'Checking and installing…';
        J.confirm2FA().then(function () {
          return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(c.domain) + '/certificate', { cert: cert.value, key: key.value }); });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not install the certificate.'); }
          key.value = ''; cert.value = '';
          close(); J.toast('The certificate is installed for ' + c.domain + '. It expires on ' + day(r.data.not_after) + '; upload a new one before then.'); load();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  function useLetsEncrypt(c) {
    var caddy = data && data.webserver === 'caddy';
    var text = caddy ? 'Caddy will get a certificate for ' + c.domain + ' by itself again. The uploaded certificate and key are deleted.'
      : c.domain + ' goes back to its Let’s Encrypt certificate. The uploaded certificate and key are deleted. If it has none yet, turn HTTPS on from the site’s page instead.';
    J.modal('Back to automatic certificates', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', text));
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Switch'); go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          return J.withCode(function () { return J.post('/api/v1/sites/' + encodeURIComponent(c.domain) + '/certificate/letsencrypt'); });
        }).then(function (r) {
          if (r.status !== 200) { throw new Error(r.data.error || 'Could not switch.'); }
          close(); J.toast(c.domain + ' uses automatic certificates again.'); load();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  // ---- The Cloudflare token --------------------------------------------------
  function tokenDialog() {
    J.modal('Cloudflare API token', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'Wildcard certificates (*.example.com) are proved with a DNS record. Create a token in Cloudflare (My Profile, API Tokens) with the permission Zone: DNS: Edit for your domains, and paste it here. It is stored readable by root only and never shown again.'));
      var t = el('input', 'field'); t.type = 'password'; t.autocomplete = 'off'; t.spellcheck = false; t.placeholder = 'API token';
      var r = el('div', 'jj-frow'); r.appendChild(el('label', 'jj-flabel', 'Token')); r.appendChild(t); body.appendChild(r);
      var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); body.appendChild(msg);
      var go = el('button', 'fm-btn fm-primary jj-addgo', 'Save token'); go.type = 'button';
      go.addEventListener('click', function () {
        var v = t.value.trim();
        if (!/^[A-Za-z0-9_-]{20,80}$/.test(v)) { msg.textContent = 'That does not look like a Cloudflare API token.'; return; }
        go.disabled = true; msg.textContent = '';
        J.confirm2FA().then(function () {
          return J.withCode(function () { return send('PUT', '/api/v1/dns/cloudflare', { token: v }); });
        }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not save the token.'); }
          t.value = ''; close(); J.toast('The Cloudflare token is saved.'); load();
        }).catch(function (e) { go.disabled = false; msg.textContent = e.message === 'Cancelled.' ? '' : e.message; });
      });
      body.appendChild(go);
    });
  }

  function clearToken() {
    J.ask({ title: 'Delete the Cloudflare token?', text: 'Wildcard certificates cannot renew without it.', confirm: 'Delete token', danger: true }).then(function (ok) {
      if (!ok) { throw new Error('Cancelled.'); }
      return J.confirm2FA();
    }).then(function () {
      return J.withCode(function () { return send('DELETE', '/api/v1/dns/cloudflare'); });
    }).then(function (x) {
      if (x.status !== 200) { throw new Error(x.data.error || 'Could not delete the token.'); }
      var w = x.data.wildcard_sites || [];
      J.toast(w.length ? 'Token deleted. These sites have wildcard certificates that will not renew: ' + w.join(', ') + '.' : 'Token deleted.', w.length > 0);
      load();
    }).catch(fail);
  }

  // ---- Drawing ---------------------------------------------------------------
  function row(c) {
    var r = el('div', 'jj-certrow');
    var who = el('div', 'jj-certname');
    var a = el('a', 'jj-certdomain', c.domain); a.href = '/sites/' + encodeURIComponent(c.domain);
    who.appendChild(a);
    var sub = [];
    if (c.source) { sub.push(SOURCE[c.source] || c.source); }
    if (c.issuer) { sub.push(c.issuer); }
    if (c.key_type) { sub.push(c.key_type); }
    who.appendChild(el('small', '', sub.join(' · ') || (c.status === 'none' ? 'Served over HTTP only' : '')));
    if (c.names && c.names.length) { who.appendChild(el('small', 'jj-certnames', c.names.join(', '))); }
    if (c.uncovered && c.uncovered.length) { who.appendChild(el('small', 'jj-certwarn', 'Not covered: ' + c.uncovered.join(', '))); }
    r.appendChild(who);
    var exp = el('div', 'jj-certexp');
    if (c.not_after) {
      exp.appendChild(el('strong', '', c.days_left < 0 ? 'expired' : c.days_left + (c.days_left === 1 ? ' day' : ' days')));
      exp.appendChild(el('small', '', (c.days_left < 0 ? 'on ' : 'until ') + day(c.not_after)));
    } else {
      exp.appendChild(el('small', '', c.status === 'managed' ? 'Renewed by Caddy' : '–'));
    }
    r.appendChild(exp);
    var st = STATUS[c.status] || [c.status, ''];
    r.appendChild(el('span', 'jj-chkpill ' + st[1], st[0]));
    var acts = el('div', 'jj-certacts');
    var up = el('button', 'envlink iconbtn', c.source === 'custom' ? 'Replace' : 'Upload'); up.type = 'button';
    up.addEventListener('click', function () { uploadDialog(c); });
    acts.appendChild(up);
    if (c.source === 'custom') {
      var le = el('button', 'envlink iconbtn', 'Automatic'); le.type = 'button'; le.title = 'Back to Let’s Encrypt';
      le.addEventListener('click', function () { useLetsEncrypt(c); });
      acts.appendChild(le);
    }
    r.appendChild(acts);
    return r;
  }

  function draw() {
    box.textContent = '';
    var list = data.certificates || [];
    var cnt = function (f) { return list.filter(f).length; };
    var soonN = cnt(function (c) { return c.status === 'expiring' || c.status === 'expired'; });
    var plain = cnt(function (c) { return c.status === 'none'; });
    var custom = cnt(function (c) { return c.source === 'custom'; });
    var secured = list.length - plain;
    var soonest = list.filter(function (c) { return c.not_after; }).reduce(function (a, c) { return a === null || c.days_left < a ? c.days_left : a; }, null);
    box.appendChild(J.tiles([
      { key: 'ok', color: soonN ? 'orange' : 'lime', label: 'With HTTPS', value: secured + ' / ' + list.length, sub: soonN ? soonN + ' need attention.' : 'Certificates are in order.' },
      { key: 'soon', color: 'purple', label: 'Next to expire', value: soonest === null ? '–' : (soonest < 0 ? 'expired' : soonest + ' d'), sub: soonest === null ? 'No dated certificate yet.' : 'Days until the closest expiry.' },
      { key: 'plain', color: 'yellow', label: 'HTTP only', value: plain, sub: plain ? 'Turn on HTTPS on the site page.' : 'Every site has HTTPS.' },
      { key: 'custom', color: 'dark', label: 'Your own', value: custom, sub: custom ? 'Replace them before they expire.' : 'All are automatic.' }
    ]));
    var soon = list.filter(function (c) { return c.status === 'expiring' || c.status === 'expired'; }).length;
    var card = J.card('Certificates', list.length ? (soon ? soon + ' need attention' : 'All fine') : '');
    if (!list.length) {
      card.appendChild(el('div', 'jj-empty', 'No websites yet. Each website’s certificate shows up here.'));
    } else {
      card.appendChild(el('p', 'jj-act-sub', 'Let’s Encrypt and Caddy renew certificates by themselves about a month before they expire. An alert is sent (Settings, Notifications) when one has less than two weeks left. Uploaded certificates must be replaced by hand.'));
      var l = el('div', 'jj-certlist');
      list.forEach(function (c) { l.appendChild(row(c)); });
      card.appendChild(l);
    }
    box.appendChild(card);

    var cf = data.cloudflare || {};
    var dns = J.card('Wildcard certificates', 'Cloudflare DNS');
    dns.appendChild(el('p', 'jj-act-sub', 'A wildcard certificate covers example.com and every name one level under it (www, shop, …). Let’s Encrypt gives one only through a DNS record, which certbot makes in Cloudflare with an API token. Then choose “Wildcard through Cloudflare” when you turn HTTPS on for a site. Nginx and Apache only; on Caddy upload a wildcard certificate instead.'));
    var st = el('div', 'jj-certcf');
    st.appendChild(el('span', 'jj-chkpill ' + (cf.plugin ? 'jj-chk-ok' : 'jj-chk-warn'), cf.plugin ? 'Plugin installed' : 'Plugin not installed'));
    st.appendChild(el('span', 'jj-chkpill ' + (cf.configured ? 'jj-chk-ok' : 'jj-chk-info'), cf.configured ? 'Token saved' : 'No token'));
    dns.appendChild(st);
    var acts = el('div', 'jj-certacts');
    if (!cf.plugin) { var comp = el('a', 'envlink iconbtn', 'Components'); comp.href = '/components'; acts.appendChild(comp); }
    var set = el('button', 'envlink iconbtn', cf.configured ? 'Replace token' : 'Save a token'); set.type = 'button';
    set.addEventListener('click', tokenDialog); acts.appendChild(set);
    if (cf.configured) { var rm = el('button', 'envlink iconbtn jj-danger', 'Delete token'); rm.type = 'button'; rm.addEventListener('click', clearToken); acts.appendChild(rm); }
    dns.appendChild(acts);
    box.appendChild(dns);
  }

  function load() {
    return J.get('/api/v1/certificates').then(function (j) {
      if (!j) { return; }
      if (j.error) { box.textContent = ''; box.appendChild(el('div', 'jj-empty', j.error)); return; }
      data = j; draw();
    });
  }
  box.appendChild(el('div', 'jj-empty', 'Loading…'));
  load();
})();
