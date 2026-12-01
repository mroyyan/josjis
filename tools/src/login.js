(function () {
  'use strict';
  var form = document.getElementById('login');
  var msg = document.getElementById('msg');
  var go = document.getElementById('go');
  var boxes = Array.prototype.slice.call(document.querySelectorAll('.code-box'));
  var boxWrap = document.getElementById('code-boxes');
  var recoveryInput = document.getElementById('recovery');
  var label = document.getElementById('code-label');
  var toggle = document.getElementById('use-recovery');
  var recovery = false;
  var defaultMsg = msg.textContent;

  function say(text, bad) {
    msg.textContent = text || defaultMsg;
    msg.classList.toggle('err', !!(text && bad));
  }

  function post(path, body) {
    return fetch(path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'josjis' },
      body: JSON.stringify(body)
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) { return { ok: r.ok, data: j }; });
    });
  }

  function paint(b) { b.classList.toggle('filled', b.value !== ''); }

  boxes.forEach(function (b, i) {
    b.addEventListener('input', function () {
      // Handles typing, and also autofill or paste of the whole code into one box.
      var d = b.value.replace(/\D/g, '');
      var n = Math.min(d.length, boxes.length - i);
      if (d.length > 1) {
        for (var k = 0; k < n; k++) { boxes[i + k].value = d.charAt(k); paint(boxes[i + k]); }
      } else {
        b.value = d; paint(b);
      }
      var next = boxes[Math.min(i + Math.max(n, 1), boxes.length - 1)];
      if (d) { next.focus(); }
    });
    b.addEventListener('keydown', function (e) {
      if (e.key === 'Backspace' && !b.value && boxes[i - 1]) { boxes[i - 1].focus(); }
    });
    b.addEventListener('paste', function (e) {
      var t = ((e.clipboardData || {}).getData('text') || '').replace(/\D/g, '').slice(0, boxes.length);
      if (!t) { return; }
      e.preventDefault();
      boxes.forEach(function (x, k) { x.value = t.charAt(k) || ''; paint(x); });
      (boxes[Math.min(t.length, boxes.length - 1)]).focus();
    });
  });

  toggle.addEventListener('click', function () {
    recovery = !recovery;
    boxWrap.hidden = recovery;
    recoveryInput.hidden = !recovery;
    label.textContent = recovery ? 'Recovery code' : 'Authenticator code';
    toggle.textContent = recovery ? 'Use an authenticator code' : 'Use a recovery code';
    (recovery ? recoveryInput : boxes[0]).focus();
  });

  function code() {
    return recovery ? recoveryInput.value.trim() : boxes.map(function (b) { return b.value; }).join('');
  }

  form.addEventListener('submit', function (e) {
    e.preventDefault();
    var c = code();
    if (!c) { say('Enter your ' + (recovery ? 'recovery' : 'authenticator') + ' code.', true); return; }
    go.disabled = true;
    say('');
    post('/api/v1/auth/login', {
      username: document.getElementById('u').value,
      password: document.getElementById('p').value
    }).then(function (r) {
      if (!(r.ok && r.data.mfa_required)) { throw new Error(r.data.error || 'Sign in failed'); }
      document.getElementById('p').value = '';
      return post(recovery ? '/api/v1/auth/recovery' : '/api/v1/auth/totp', { code: c });
    }).then(function (r) {
      if (!r.ok) { throw new Error(r.data.error || 'Sign in failed'); }
      window.location.assign('/');
    }).catch(function (err) {
      say(err.message, true);
      go.disabled = false;
    });
  });
})();
