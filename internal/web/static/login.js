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

  // The code is asked for in a dialog after the password step, not on the form.
  var codeGroup = boxWrap.parentElement;
  var dlg = document.createElement('dialog');
  dlg.className = 'jj-dialog jj-code';
  dlg.setAttribute('aria-labelledby', 'jj-code-title');
  var dform = document.createElement('form');
  dform.noValidate = true;
  var dtitle = document.createElement('h2');
  dtitle.id = 'jj-code-title';
  dtitle.className = 'd jj-dtitle';
  dtitle.innerHTML = 'Two-step <span class="ucad0bd">check.</span>';
  var dtext = document.createElement('p');
  dtext.className = 'jj-dtext';
  dtext.textContent = 'Enter the current code from your authenticator app.';
  var dmsg = document.createElement('div');
  dmsg.className = 'jj-dmsg';
  dmsg.setAttribute('role', 'alert');
  var dgo = document.createElement('button');
  dgo.type = 'submit';
  dgo.className = 'u1orljfw jj-dgo';
  dgo.innerHTML = go.innerHTML.replace('Sign in', 'Verify');
  var dcancel = document.createElement('button');
  dcancel.type = 'button';
  dcancel.className = 'jj-dclose';
  dcancel.setAttribute('aria-label', 'Close');
  dcancel.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
  dform.appendChild(dtitle); dform.appendChild(dtext);
  dform.appendChild(codeGroup);
  dform.appendChild(dmsg);
  dform.appendChild(dgo);
  var links = document.createElement('div');
  links.className = 'jj-dlinks';
  links.appendChild(toggle);
  dform.appendChild(links);
  dlg.appendChild(dcancel);
  dlg.appendChild(dform);
  document.body.appendChild(dlg);
  dcancel.addEventListener('click', function () { dlg.close(); });
  dlg.addEventListener('close', function () {
    go.disabled = false;
    boxes.forEach(function (b) { b.value = ''; paint(b); });
    recoveryInput.value = '';
    dmsg.textContent = '';
    document.getElementById('p').focus();
  });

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

  // Step 1: the password. The panel answers that a code is needed.
  form.addEventListener('submit', function (e) {
    e.preventDefault();
    var u = document.getElementById('u').value, p = document.getElementById('p').value;
    if (!u || !p) { say('Enter your username and password.', true); return; }
    go.disabled = true;
    say('');
    post('/api/v1/auth/login', { username: u, password: p }).then(function (r) {
      if (!(r.ok && r.data.mfa_required)) { throw new Error(r.data.error || 'Sign in failed'); }
      document.getElementById('p').value = '';
      dlg.showModal();
      boxes[0].focus();
    }).catch(function (err) {
      say(err.message, true);
      go.disabled = false;
    });
  });

  // Step 2: the code, in the dialog.
  dform.addEventListener('submit', function (e) {
    e.preventDefault();
    var c = code();
    if (!c) { dmsg.textContent = 'Enter your ' + (recovery ? 'recovery' : 'authenticator') + ' code.'; return; }
    dgo.disabled = true;
    dmsg.textContent = '';
    post(recovery ? '/api/v1/auth/recovery' : '/api/v1/auth/totp', { code: c }).then(function (r) {
      if (!r.ok) { throw new Error(r.data.error || 'Sign in failed'); }
      window.location.assign('/');
    }).catch(function (err) {
      // After a wrong code the panel may have dropped the half-finished sign-in,
      // so go back to the password step with the reason shown there.
      dlg.close();
      say(err.message, true);
    }).then(function () { dgo.disabled = false; });
  });
})();
