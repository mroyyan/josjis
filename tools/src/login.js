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

  // Say where this page was opened from, not a fixed address: a tunnel, a private network or a public HTTPS address.
  (function () {
    var hint = document.querySelector('.uyzxt05');
    if (!hint) { return; }
    var h = window.location.hostname, kind;
    if (window.location.protocol === 'https:') { kind = 'secure connection'; }
    else if (h === '127.0.0.1' || h === 'localhost' || h === '[::1]') { kind = 'SSH tunnel'; }
    else { kind = 'private network'; }
    hint.textContent = window.location.origin + ' \u00b7 ' + kind;
  })();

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


  // ---- Passkeys ------------------------------------------------------------------
  // After the password, a passkey can stand in for the authenticator code. If the
  // account allows it, a passkey alone signs in (it counts as password and code).
  var canPasskey = !!(window.PublicKeyCredential && navigator.credentials && navigator.credentials.get);
  function toBuf(v) {
    v = v.replace(/-/g, '+').replace(/_/g, '/');
    while (v.length % 4) { v += '='; }
    var bin = atob(v), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) { out[i] = bin.charCodeAt(i); }
    return out.buffer;
  }
  function fromBuf(buf) {
    var b = new Uint8Array(buf), bin = '';
    for (var i = 0; i < b.length; i++) { bin += String.fromCharCode(b[i]); }
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  // Runs one passkey sign-in: options from optPath, the browser's prompt, the answer to finPath.
  function passkeySignIn(optPath, finPath) {
    return post(optPath, {}).then(function (r) {
      if (!r.ok) { throw new Error(r.data.error || 'Sign in failed'); }
      var o = r.data;
      return navigator.credentials.get({ publicKey: {
        challenge: toBuf(o.challenge), rpId: o.rpId, timeout: o.timeout, userVerification: o.userVerification,
        allowCredentials: (o.allowCredentials || []).map(function (c) { return { type: c.type, id: toBuf(c.id), transports: c.transports }; })
      } });
    }).then(function (cred) {
      if (!cred) { throw new Error('Sign in cancelled.'); }
      var h = cred.response.userHandle;
      return post(finPath, {
        credential_id: fromBuf(cred.rawId), client_data: fromBuf(cred.response.clientDataJSON),
        authenticator_data: fromBuf(cred.response.authenticatorData), signature: fromBuf(cred.response.signature),
        user_handle: h ? fromBuf(h) : ''
      });
    }).then(function (r) {
      if (!r.ok) { throw new Error(r.data.error || 'Sign in failed'); }
      window.location.assign('/');
    });
  }
  function passkeyError(err) {
    return err && err.name === 'NotAllowedError' ? 'The passkey request was cancelled or timed out.' : err.message;
  }

  var usePasskey = document.createElement('button');
  usePasskey.type = 'button';
  usePasskey.className = 'u1jei1q5 linkbtn';
  usePasskey.textContent = 'Use a passkey';
  usePasskey.hidden = true;
  links.insertBefore(usePasskey, toggle);
  usePasskey.addEventListener('click', function () {
    dmsg.textContent = '';
    usePasskey.disabled = true;
    passkeySignIn('/api/v1/auth/passkey/options', '/api/v1/auth/passkey').catch(function (err) {
      if (err && err.name === 'NotAllowedError') { dmsg.textContent = passkeyError(err); return; }
      // After a refusal the panel may have dropped the half-finished sign-in, so go back to the password step.
      dlg.close();
      say(err.message, true);
    }).then(function () { usePasskey.disabled = false; });
  });

  if (canPasskey) {
    var alone = document.createElement('button');
    alone.type = 'button';
    alone.className = 'u1jei1q5 linkbtn';
    alone.textContent = 'Sign in with a passkey';
    form.appendChild(alone);
    alone.addEventListener('click', function () {
      say('');
      alone.disabled = true;
      passkeySignIn('/api/v1/auth/passkey/login/options', '/api/v1/auth/passkey/login').catch(function (err) {
        say(passkeyError(err), true);
      }).then(function () { alone.disabled = false; });
    });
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
      usePasskey.hidden = !(canPasskey && r.data.passkeys);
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
