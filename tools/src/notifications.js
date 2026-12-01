(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }
  function reauth() {
    return J.post('/api/v1/auth/reauth', { code: document.getElementById('ncode').value.trim() }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }
  var NAMES = [
    ['A task fails', 'An install, update, deploy, restore or other background task ended with an error.'],
    ['A backup fails', 'A scheduled backup could not be made. A backup you do not hear about is a backup you do not have.'],
    ['A site is isolated', 'Someone isolated a site, usually after an incident.'],
    ['An account is locked', 'Too many wrong passwords on one account.'],
    ['The disk is almost full', 'Used space passed 90 percent. Sent at most once a day.']
  ];
  var ev = document.getElementById('events');
  NAMES.forEach(function (n) {
    var r = J.el('div', 'infrow');
    r.appendChild(J.el('div', 't', n[0]));
    r.appendChild(J.el('div', 'd', n[1]));
    ev.appendChild(r);
  });
  var foot = J.el('div', 'u1qazhe3', 'The same alert is sent at most once an hour, so a loop cannot flood your channel. Messages never contain passwords, keys or the webhook address.');
  ev.appendChild(foot);

  function load() {
    return J.get('/api/v1/notifications').then(function (j) {
      if (!j) { return; }
      if (j.error) { say(j.error === 403 ? 'Only administrators can manage notifications.' : 'Could not load.', true); return; }
      document.getElementById('hookhost').textContent = j.configured ? j.host : 'Not set';
    });
  }
  document.getElementById('hook').addEventListener('submit', function (e) {
    e.preventDefault();
    say('');
    reauth().then(function () { return J.post('/api/v1/notifications', { url: document.getElementById('url').value.trim() }); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not save.'); }
      document.getElementById('url').value = '';
      say('Saved. Send a test message to check it.');
      return load();
    }).catch(function (err) { say(err.message, true); });
  });
  document.getElementById('test').addEventListener('click', function () {
    say('Sending…');
    J.post('/api/v1/notifications/test', {}).then(function (r) {
      say(r.status === 200 ? 'Sent. Check your channel.' : (r.data.error || 'It did not work.'), r.status !== 200);
    });
  });
  document.getElementById('clear').addEventListener('click', function () {
    if (!window.confirm('Remove the webhook? You will stop receiving alerts.')) { return; }
    reauth().then(function () { return J.post('/api/v1/notifications', { url: '' }); }).then(function (r) {
      if (r.status !== 200) { throw new Error(r.data.error || 'Could not remove.'); }
      say('Removed.');
      return load();
    }).catch(function (err) { say(err.message, true); });
  });
  load();
})();
