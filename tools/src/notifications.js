// Notifications: where alerts go, and which ones are sent.
(function () {
  'use strict';
  var J = window.JJ;
  var box = document.getElementById('st');
  if (!box) { return; }
  var NAMES = [
    ['A task fails', 'An install, update, deploy, restore or other background task ended with an error.'],
    ['A backup fails', 'A scheduled backup could not be made. A backup you do not hear about is a backup you do not have.'],
    ['A site is isolated', 'Someone isolated a site, usually after an incident.'],
    ['An account is locked', 'Too many wrong passwords on one account.'],
    ['The disk is almost full', 'Used space passed 90 percent. Sent at most once a day.']
  ];
  var hookTile = null;
  function el(tag, cls, text) { return J.el(tag, cls, text); }
  function fail(e) { if (e && e.message !== 'Cancelled.') { J.toast(e.message, true); } }

  function load() {
    return J.get('/api/v1/notifications').then(function (j) {
      if (!j) { return; }
      if (j.error) { J.toast(j.error === 403 ? 'Only administrators can manage notifications.' : 'Could not load.', true); return; }
      var n = hookTile.querySelector('.jj-tn');
      n.textContent = j.configured ? j.host : 'Not set';
      hookTile.querySelector('.jj-ts').textContent = j.configured ? 'Alerts go to this address. The address itself is stored encrypted and never shown again.' : 'Add a webhook address to receive alerts in your chat or monitoring tool.';
    });
  }

  var bento = el('div', 'jj-bento jj-bento-rev');
  var side = el('div', 'jj-bento-side jj-fwside');
  hookTile = J.tile('lime', 'Webhook', 'Not set', '…');
  hookTile.querySelector('.jj-tn').classList.add('jj-tnsmall');
  side.appendChild(hookTile);

  var form = J.card('Webhook address');
  var r = el('div', 'jj-frow');
  r.appendChild(el('label', 'jj-flabel', 'Address'));
  var url = el('input', 'field'); url.placeholder = 'https://hooks.example.com/…'; url.autocomplete = 'off'; url.spellcheck = false; url.type = 'url';
  r.appendChild(url);
  r.appendChild(el('div', 'jj-fhint', 'It is stored encrypted and never shown again.'));
  form.appendChild(r);
  var msg = el('div', 'jj-dmsg'); msg.setAttribute('role', 'alert'); form.appendChild(msg);
  var save = el('button', 'fm-btn fm-primary jj-addgo', 'Save webhook');
  save.type = 'button';
  save.addEventListener('click', function () {
    if (!url.value.trim()) { msg.textContent = 'Type the webhook address.'; return; }
    save.disabled = true; msg.textContent = '';
    J.confirm2FA().then(function () { return J.post('/api/v1/notifications', { url: url.value.trim() }); }).then(function (x) {
      if (x.status !== 200) { throw new Error(x.data.error || 'Could not save.'); }
      url.value = '';
      J.toast('Saved. Send a test message to check it.');
      return load();
    }).catch(function (e) { if (e.message !== 'Cancelled.') { msg.textContent = e.message; } }).then(function () { save.disabled = false; });
  });
  form.appendChild(save);
  var tools = el('div', 'jj-wptools jj-hooktools');
  var test = el('button', 'fm-btn fm-small', 'Send a test message');
  test.type = 'button';
  test.addEventListener('click', function () {
    test.disabled = true; test.textContent = 'Sending…';
    J.post('/api/v1/notifications/test', {}).then(function (x) {
      J.toast(x.status === 200 ? 'Sent. Check your channel.' : (x.data.error || 'It did not work.'), x.status !== 200);
    }).then(function () { test.disabled = false; test.textContent = 'Send a test message'; });
  });
  var clear = el('button', 'fm-btn fm-small', 'Remove');
  clear.type = 'button';
  clear.addEventListener('click', function () {
    J.modal('Remove the webhook?', function (body, close) {
      body.appendChild(el('p', 'jj-dtext', 'You stop receiving alerts.'));
      var go = el('button', 'fm-btn jj-addgo fm-danger', 'Remove webhook');
      go.type = 'button';
      go.addEventListener('click', function () {
        go.disabled = true;
        J.confirm2FA().then(function () { return J.post('/api/v1/notifications', { url: '' }); }).then(function (x) {
          if (x.status !== 200) { throw new Error(x.data.error || 'Could not remove.'); }
          close(); J.toast('Removed.'); return load();
        }).catch(function (e) { go.disabled = false; fail(e); });
      });
      body.appendChild(go);
    });
  });
  tools.appendChild(test); tools.appendChild(clear);
  form.appendChild(tools);
  side.appendChild(form);

  var main = el('div', 'jj-bento-main');
  var c = J.card('What you will be told');
  NAMES.forEach(function (n) {
    var row = el('div', 'jj-act');
    var t = el('div', 'jj-act-text');
    t.appendChild(el('div', 'jj-act-title', n[0]));
    t.appendChild(el('div', 'jj-act-sub', n[1]));
    row.appendChild(t);
    c.appendChild(row);
  });
  c.appendChild(el('p', 'jj-dtext jj-hookfoot', 'The same alert is sent at most once an hour, so a loop cannot flood your channel. Messages never contain passwords, keys or the webhook address.'));
  main.appendChild(c);
  bento.appendChild(side); bento.appendChild(main);
  box.appendChild(bento);
  load();
})();
