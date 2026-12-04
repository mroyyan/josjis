// The pages of one website (environment, deployments, files, protection) share
// one frame: where you are (Websites > the domain), what the site is, and tabs
// to move between its pages.
(function () {
  'use strict';
  var m = /^\/sites\/([^/]+)(?:\/(env|deployments|protect|files|wordpress|tasks|access|performance|activity|processes|sftp|staging))?$/.exec(window.location.pathname);
  if (m && m[1] === 'new') { return; }
  var header = document.querySelector('body > div > header');
  if (!m || !header) { return; }
  var domain = decodeURIComponent(m[1]), page = m[2] || 'overview';
  document.body.classList.add('jj-sitepage');

  var base = '/sites/' + encodeURIComponent(domain);
  var ALL = [
    ['overview', 'Overview', base],
    ['deployments', 'Deployments', base + '/deployments'],
    ['env', 'Environment', base + '/env'],
    ['wordpress', 'WordPress', base + '/wordpress'],
    ['files', 'Files', base + '/files'],
    ['access', 'Access', base + '/access'],
    ['protect', 'Protection', base + '/protect'],
    ['tasks', 'Tasks', base + '/tasks'],
    ['performance', 'Performance', base + '/performance'],
    ['processes', 'Processes', base + '/processes'],
    ['activity', 'Activity', base + '/activity'],
    ['sftp', 'SFTP', base + '/sftp'],
    ['staging', 'Staging', base + '/staging']
  ];
  var BY_KIND = {
    static: ['overview', 'deployments', 'env', 'files', 'access', 'activity', 'staging'],
    // A PHP site that is not in release mode is changed with Files or SFTP; its Deployments page is opened from the Overview.
    php: ['overview', 'wordpress', 'files', 'tasks', 'processes', 'sftp', 'access', 'performance', 'protect', 'activity', 'staging'],
    // A PHP site in release mode: code comes from deploys; WordPress and staging do not apply.
    phprel: ['overview', 'deployments', 'files', 'tasks', 'processes', 'sftp', 'access', 'performance', 'protect', 'activity'],
    app: ['overview', 'deployments', 'env', 'processes', 'access', 'protect', 'activity', 'staging']
  };

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }

  // The frame's room is already in the page (so nothing shifts); fill it.
  var bar = document.getElementById('jj-sitebar') || el('div', 'jj-sitebar');
  var back = el('a', 'jj-back', '\u2039 Websites');
  back.href = '/sites';
  var head = el('div', 'jj-sitehead');
  var mark = el('span', 'jj-sitemark', domain.slice(0, 2).toUpperCase());
  // The logo of what the site runs; the last known one is kept so it is there from the first frame.
  var LOGO_KEY = 'jj-sitelogo-' + domain;
  function paintMark(info) {
    if (!info || !window.JJ.siteLogo) { return; }
    var l = window.JJ.siteLogo(info, 28);
    mark.textContent = ''; mark.classList.add('jj-sitemark-logo');
    mark.setAttribute('role', 'img'); mark.setAttribute('aria-label', l.name);
    mark.appendChild(l.node);
  }
  try { paintMark(JSON.parse(window.sessionStorage.getItem(LOGO_KEY) || 'null')); } catch (e) { /* not kept */ }
  var product0 = '';
  try { product0 = (JSON.parse(window.sessionStorage.getItem(LOGO_KEY) || 'null') || {}).product || ''; } catch (e) { product0 = ''; }
  var name = el('h2', 'd jj-sitename', domain);
  var chips = el('div', 'jj-sitechips');
  head.appendChild(mark); head.appendChild(name); head.appendChild(chips);
  var tabs = el('nav', 'jj-sitetabs');
  tabs.setAttribute('aria-label', 'Pages of ' + domain);
  bar.appendChild(back); bar.appendChild(head); bar.appendChild(tabs);
  if (!bar.parentNode) { header.parentNode.insertBefore(bar, header.nextSibling); }

  function drawTabs(kind, product) {
    var keep = (BY_KIND[kind] || ['overview']).filter(function (k) { return k !== 'wordpress' || product === 'wordpress'; });
    tabs.textContent = '';
    ALL.forEach(function (t) {
      if (keep.indexOf(t[0]) < 0 && t[0] !== page) { return; }
      var a = el('a', 'jj-sitetab' + (t[0] === page ? ' on' : ''), t[1]);
      a.href = t[2];
      if (t[0] === page) { a.setAttribute('aria-current', 'page'); }
      tabs.appendChild(a);
    });
    // A site with no other pages has nothing to switch to.
    tabs.hidden = tabs.children.length <= 1;
  }
  // The kind of site is remembered, so the tabs are all there from the first frame
  // when you move between a site's pages.
  var KIND_KEY = 'jj-sitekind-' + domain, kind0 = '';
  try { kind0 = window.sessionStorage.getItem(KIND_KEY) || ''; } catch (e) { kind0 = ''; }
  drawTabs(kind0, product0);

  // Leave out the page's own, older tab group and the small domain line above its title.
  Array.prototype.forEach.call(document.querySelectorAll('.uq77zq7, .uurj05q'), function (g) { g.hidden = true; });
  Array.prototype.forEach.call(document.querySelectorAll('body > div div, body > div span'), function (e) {
    if (e.children.length === 0 && e.textContent.trim() === domain && !bar.contains(e)) { e.hidden = true; }
  });

  // A row of the old layout that is now empty would still add its gap; drop it.
  Array.prototype.forEach.call(header.parentNode.children, function (row) {
    // The content of the new pages is filled in later by their own script; never drop it.
    if (row === header || row === bar || row.hidden || row.id === 'overview' || row.id === 'fm' || row.id === 'tasks' || row.hasAttribute('data-jj-page')) { return; }
    var shown = Array.prototype.filter.call(row.querySelectorAll('*'), function (e) { return !e.hidden && !e.closest('[hidden]'); });
    var text = Array.prototype.some.call(shown, function (e) { return e.children.length === 0 && e.textContent.trim() !== ''; });
    var control = row.querySelector('input, button, textarea, select, svg, img, a');
    if ((!text && !control) || row.offsetHeight === 0) { row.hidden = true; }
  });

  fetch('/api/v1/sites', { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.json() : null; }).then(function (j) {
    var s = j && (j.sites || []).filter(function (x) { return x.domain === domain; })[0];
    if (!s) { return; }
    var k = s.kind === 'php' && s.releases ? 'phprel' : s.kind;
    try { window.sessionStorage.setItem(KIND_KEY, k); } catch (e) { /* not kept */ }
    drawTabs(k, s.product || '');
    var info = { kind: s.kind, runtime: s.runtime || '', product: s.product || '' };
    try { window.sessionStorage.setItem(LOGO_KEY, JSON.stringify(info)); } catch (e) { /* not kept */ }
    paintMark(info);
    if (s.isolated) { chips.appendChild(el('span', 'jj-chip jj-warn', 'Isolated')); }
  });
})();
