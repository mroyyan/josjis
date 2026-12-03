// Colour theme: dark (the default), light, or whatever the system prefers. The choice
// is kept per browser. Loaded in <head> before the style sheets, so the very first
// paint already has the right colours (the panel's CSP allows no inline script).
(function () {
  'use strict';
  var KEY = 'jj-theme';
  var root = document.documentElement;
  var mq = null;
  try { mq = window.matchMedia('(prefers-color-scheme: light)'); } catch (e) { mq = null; }
  function valid(v) { return v === 'light' || v === 'system' ? v : 'dark'; }
  var mem = 'dark'; // when the browser keeps nothing (storage blocked), the choice lasts for this page
  function choice() {
    try { var v = window.localStorage.getItem(KEY); if (v !== null) { return valid(v); } } catch (e) { /* blocked */ }
    return mem;
  }
  function apply(c) {
    var light = c === 'light' || (c === 'system' && !!mq && mq.matches);
    root.setAttribute('data-theme', light ? 'light' : 'dark');
  }
  apply(choice());
  function follow() { if (choice() === 'system') { apply('system'); } }
  if (mq) {
    if (mq.addEventListener) { mq.addEventListener('change', follow); } else if (mq.addListener) { mq.addListener(follow); }
  }
  // Another tab of the panel changed it.
  window.addEventListener('storage', function (e) { if (e.key === KEY) { apply(choice()); } });
  window.JJTheme = {
    get: choice,
    set: function (c) {
      c = valid(c);
      mem = c;
      try { window.localStorage.setItem(KEY, c); } catch (e) { /* private window: this page only */ }
      apply(c);
    }
  };
})();
