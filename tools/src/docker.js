(function () {
  'use strict';
  var J = window.JJ;
  var msg = document.getElementById('msg');
  function say(t, bad) { msg.textContent = t || ''; msg.classList.toggle('err', !!(t && bad)); }

  function reauth(code) {
    return J.post('/api/v1/auth/reauth', { code: code }).then(function (r) {
      if (r.status !== 200) { throw new Error('That code was not accepted. A code that was just used cannot be used again: wait for the next one.'); }
    });
  }
  function ask(what) {
    var c = window.prompt('Authenticator code to ' + what + ':');
    return c ? reauth(c.trim()) : Promise.reject(new Error('Cancelled.'));
  }
  function poll(id, done) {
    J.get('/api/v1/jobs/' + id).then(function (j) {
      if (j && j.state === 'running') { setTimeout(function () { poll(id, done); }, 2500); return; }
      done(j && j.state === 'ok' ? '' : ((j && j.error) || 'The task did not finish.'));
    });
  }

  function btn(label, fn) {
    var b = J.el('button', 'udnaj25', label);
    b.type = 'button';
    b.addEventListener('click', fn);
    return b;
  }

  function load() {
    return J.get('/api/v1/docker').then(function (j) {
      var list = document.getElementById('list');
      if (!j) { return; }
      list.textContent = '';
      if (j.error) {
        document.getElementById('dstate').textContent = j.error === 403 ? 'Admins only' : 'Not ready';
        list.appendChild(J.el('div', 'u1qazhe3', j.error === 403 ? 'Only administrators can manage containers.' : 'Install Docker from Components first, then reload.'));
        return;
      }
      document.getElementById('dstate').textContent = j.containers.length + (j.containers.length === 1 ? ' container' : ' containers');
      if (!j.containers.length) { list.appendChild(J.el('div', 'u1qazhe3 empty', 'No containers yet.')); }
      j.containers.forEach(function (c) {
        var row = J.el('div', 'frow');
        row.appendChild(J.el('span', 'fn', c.name));
        row.appendChild(J.el('span', 'fm', c.image));
        row.appendChild(J.el('span', 'fm', c.status + (c.ports ? ' · ' + c.ports : '')));
        function op(verb, ask1) {
          return btn(verb.charAt(0).toUpperCase() + verb.slice(1), function () {
            if (verb === 'remove' && !window.confirm('Remove ' + c.name + '? Its data is lost.')) { return; }
            ask(verb + ' ' + c.name).then(function () { return J.post('/api/v1/docker/containers/' + encodeURIComponent(c.name) + '/' + verb, {}); }).then(function (r) {
              if (r.status !== 200) { throw new Error(r.data.error || 'It did not work.'); }
              say(c.name + ': ' + verb + ' done.'); return load();
            }).catch(function (e) { say(e.message, true); });
          });
        }
        row.appendChild(c.state === 'running' ? op('stop') : op('start'));
        row.appendChild(op('restart'));
        row.appendChild(btn('Logs', function () {
          J.get('/api/v1/docker/containers/' + encodeURIComponent(c.name) + '/logs').then(function (l) {
            if (!l || l.error) { say('Could not read the log.', true); return; }
            document.getElementById('logtitle').textContent = 'Log: ' + c.name;
            document.getElementById('logtext').textContent = l.logs || '(empty)';
            document.getElementById('logbox').hidden = false;
          });
        }));
        row.appendChild(op('remove'));
        list.appendChild(row);
      });
    });
  }

  function parseEnv(text) {
    var env = {};
    text.split('\n').forEach(function (l) {
      l = l.trim();
      if (!l) { return; }
      var i = l.indexOf('=');
      if (i < 1) { throw new Error('Environment lines look like KEY=value.'); }
      env[l.slice(0, i)] = l.slice(i + 1);
    });
    return env;
  }

  document.getElementById('run').addEventListener('submit', function (e) {
    e.preventDefault();
    var go = document.getElementById('go');
    go.disabled = true; say('');
    var body;
    try {
      body = {
        name: document.getElementById('cname').value.trim(), image: document.getElementById('cimage').value.trim(),
        host_port: parseInt(document.getElementById('hport').value, 10) || 0,
        container_port: parseInt(document.getElementById('cport').value, 10) || 0,
        memory_mb: parseInt(document.getElementById('cmem').value, 10) || 0,
        env: parseEnv(document.getElementById('cenv').value)
      };
    } catch (err) { say(err.message, true); go.disabled = false; return; }
    reauth(document.getElementById('ccode').value.trim()).then(function () { return J.post('/api/v1/docker/containers', body); }).then(function (r) {
      if (r.status !== 202) { throw new Error(r.data.error || 'Could not start.'); }
      document.getElementById('ccode').value = '';
      say('Pulling the image and starting it…');
      poll(r.data.job, function (err) { go.disabled = false; say(err || 'Started.', !!err); if (!err) { load(); } });
    }).catch(function (err) { say(err.message, true); go.disabled = false; });
  });

  load();
})();
