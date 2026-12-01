#!/usr/bin/env node
// Turns the converted design screens (design/build) into the real, wired pages
// embedded in the Go binary. Run after uibuild.mjs and fonts.mjs:
//
//   node tools/livepages.mjs
//
// Output: internal/web/static/{login.html,index.html} and static/ui/*.
// The pages contain no inline script or style (the panel's CSP forbids both).

import fs from 'node:fs';
import path from 'node:path';

const SRC = 'design/build';
const DST = 'internal/web/static';
fs.mkdirSync(path.join(DST, 'ui', 'fonts'), { recursive: true });

for (const f of ['ui.css', 'fonts.css']) fs.copyFileSync(path.join(SRC, f), path.join(DST, 'ui', f));
for (const f of fs.readdirSync(path.join(SRC, 'fonts'))) {
  fs.copyFileSync(path.join(SRC, 'fonts', f), path.join(DST, 'ui', 'fonts', f));
}

function must(s, re, repl) {
  if (!re.test(s)) throw new Error(`pattern not found: ${re}`);
  return s.replace(re, repl);
}

function shell(html, title, script) {
  html = must(html, /<title>[^<]*<\/title>/, `<title>${title}</title>`);
  html = must(html, /href="fonts\.css"/, 'href="/static/ui/fonts.css"');
  html = must(html, /href="ui\.css"/, 'href="/static/ui/ui.css"');
  html = must(html, /<link rel="stylesheet" href="\/static\/ui\/ui\.css">/,
    '$&\n<link rel="stylesheet" href="/static/app.css">');
  html = must(html, /<\/body>/, script.split(',').map((x) => `<script src="/static/${x}"></script>`).join('\n') + '\n</body>');
  return html.replace(/\n{3,}/g, '\n\n');
}

const ROUTES = { 'PanelDash.html': '/', 'PanelLogs.html': '/logs', 'PanelSettings.html': '/settings', 'PanelComponents.html': '/components' };

// Pages that exist are links; the rest of the tabs are shown but disabled.
function nav(h) {
  h = h.replace(/<a class="(uet4i4|u1f364pg)" href="(Panel\w+\.html)">([^<]+)<\/a>/g, (m, cls, file, text) =>
    ROUTES[file]
      ? `<a class="${cls}" href="${ROUTES[file]}">${text}</a>`
      : `<span class="${cls} soon" aria-disabled="true" title="Not available yet">${text}</span>`);
  h = must(h, /<a class="u1v3jtza" href="PanelLogin\.html" aria-label="Sign out">([\s\S]*?)<\/a>/,
    '<button class="u1v3jtza iconbtn" type="button" id="logout" aria-label="Sign out">$1</button>');
  return h.replace(/<button class="u8fich7">\s*<span class="ucubldv"><\/span>sg-vps-01\s*<\/button>/,
    '<button class="u8fich7" type="button" tabindex="-1"><span class="ucubldv"></span><span id="host">server</span></button>');
}

// ---- Sign in -------------------------------------------------------------
{
  let h = fs.readFileSync(path.join(SRC, 'PanelLogin.html'), 'utf8');
  h = must(h, /<input class="f" id="u" value="owner">/,
    '<input class="f" id="u" name="username" autocomplete="username" autocapitalize="none" spellcheck="false" required>');
  h = must(h, /<input class="f u5hr8xi" id="p" type="password" value="correcthorse">/,
    '<input class="f" id="p" name="password" type="password" autocomplete="current-password" required>');
  // The six code boxes become real inputs (the filled/empty look is toggled by login.js).
  h = must(h, /<div class="l">Authenticator code<\/div>\s*<div class="umm2ujz">[\s\S]*?<\/div>\s*<\/div>/, () => {
    const boxes = Array.from({ length: 6 }, (_, i) =>
      `<input class="d u1yf00cf code-box" inputmode="numeric" pattern="[0-9]*" aria-label="Digit ${i + 1}" autocomplete="${i === 0 ? 'one-time-code' : 'off'}">`).join('\n          ');
    return `<label class="l" id="code-label" for="c1">Authenticator code</label>
      <div class="umm2ujz" id="code-boxes">
          ${boxes}
      </div>
      <input class="f" id="recovery" name="recovery" autocomplete="off" spellcheck="false" hidden>
    </div>`;
  });
  h = must(h, /<a class="uxjv3pw" href="[^"]*">Sign in\s*([\s\S]*?)<\/a>/,
    '<button class="uxjv3pw" type="submit" id="go">Sign in\n      $1</button>');
  h = must(h, /<div class="u8c7ozw">[^<]*<\/div>/,
    '<div class="u8c7ozw" id="msg" role="alert" aria-live="polite">Failed attempts are logged and the account is locked after 5 tries.</div>');
  h = must(h, /<a class="u1jei1q5" href="[^"]*">[^<]*<\/a>/,
    '<button class="u1jei1q5 linkbtn" type="button" id="use-recovery">Use a recovery code</button>');
  // wrap the form column in <form>
  h = must(h, /<section class="u1h58iuo">/, '<form class="u1h58iuo" id="login" autocomplete="on" novalidate>');
  h = must(h, /(<button class="u1jei1q5[\s\S]*?<\/button>)\s*<\/section>/, '$1\n  </form>');
  h = h.replace('<input class="d u1yf00cf code-box" inputmode="numeric" pattern="[0-9]*" aria-label="Digit 1"',
    '<input class="d u1yf00cf code-box" id="c1" inputmode="numeric" pattern="[0-9]*" aria-label="Digit 1"');
  fs.writeFileSync(path.join(DST, 'login.html'), shell(h, 'JosJis · Sign in', 'login.js'));
}

// ---- Dashboard -----------------------------------------------------------
{
  let h = fs.readFileSync(path.join(SRC, 'PanelDash.html'), 'utf8');
  h = nav(h);
  // Headline facts
  h = must(h, /<span class="umi4u2l">Ubuntu 24\.04<\/span>/, '<span class="umi4u2l" id="who">…</span>');
  h = must(h, /<span class="umi4u2l">Uptime 42 days<\/span>/, '<span class="umi4u2l" id="uptime">Uptime …</span>');
  h = must(h, /<span class="u1b29gzr">Self-hosted<\/span>/, '<span class="u1b29gzr" id="load">Load …</span>');
  h = must(h, /<h1 class="d u305g2u">All systems<br>running smooth\.<\/h1>/,
    '<h1 class="d u305g2u" id="headline">Checking<br>your server.</h1>');
  // Memory tile is real; the others show what is not collected yet.
  h = must(h, /<div class="d u1gsnnke">3\.1<span class="uy1rst2"> GB<\/span><\/div>/,
    '<div class="d u1gsnnke"><span id="mem-used">–</span><span class="uy1rst2" id="mem-unit"> GB</span></div>');
  h = must(h, /<div class="u7xiomh"><\/div>/, '<div class="u7xiomh" id="mem-bar"></div>');
  h = must(h, /of 8 GB · swap unused/, '<span id="mem-sub">of – GB</span>');
  h = must(h, /<div class="d u1gsnnke">23<span class="u7trqxj">%<\/span><\/div>/,
    '<div class="d u1gsnnke">–</div>');
  h = h.replace(/CPU · 4 CORES/, 'CPU · LOAD');
  h = must(h, /<div class="d u1gsnnke">61<span class="u7trqxj">%<\/span><\/div>/, '<div class="d u1gsnnke">–</div>');
  h = h.replace(/<div class="u1hrhxjj"><div class="u1afppbr"><\/div><\/div>/, '<div class="u1hrhxjj"></div>');
  h = h.replace('92 GB of 150 GB used', 'Not collected yet');
  h = h.replace(/<span class="d uzeemfq">[\d.]+ <span class="u1o5c7c3">MB\/s<\/span><\/span>/g,
    '<span class="d uzeemfq">–</span>');
  // Sections without a data source yet are removed rather than faked.
  h = must(h, /<div class="u16w21p">[\s\S]*?<\/div>\s*<\/section>\s*<section class="ud810uh">/,
    '<div class="u16w21p"></div>\n    </section>\n    <section class="ud810uh">');
  h = must(h, /<section class="u1tlep0l">[\s\S]*?<\/section>/,
    `<section class="u1tlep0l">
      <div class="d uj1upkj">Services</div>
      <div class="ul2ch3r"><span class="uo055rb">Nothing installed yet.</span></div>
    </section>`);
  h = must(h, /<section class="u1y61jt9">[\s\S]*?<\/section>/,
    `<section class="u1y61jt9">
      <div class="u1nfeoow"><div class="d u1sp4o11">Requests · 24h</div></div>
      <div class="u1qazhe3">Appears once a web server is installed.</div>
    </section>`);
  h = must(h, /<a class="u19vvfns" href="PanelAddSite\.html">[\s\S]*?<\/a>/,
    `<div class="u19vvfns">
        <div class="d ui5pjfa">Nothing<br>installed</div>
      </div>`);
  h = must(h, /<div><div class="d ui86h7f">Today, 03:00<\/div><div class="u1qazhe3">Encrypted · 2\.4 GB<\/div><\/div>/,
    '<div><div class="d ui86h7f">None yet</div></div>');
  fs.writeFileSync(path.join(DST, 'index.html'), shell(h, 'JosJis · Server Panel', 'app.js'));
}

// ---- Logs ----------------------------------------------------------------
{
  let h = nav(fs.readFileSync(path.join(SRC, 'PanelLogs.html'), 'utf8'));
  h = must(h, /<div class="u1n4jbrn">[\s\S]*?<\/div>\s*<\/div>\s*<div class="ul7e0yt">/,
    '<div class="u1n4jbrn"><span class="u1kd5vx6">Panel audit</span></div>\n  </div>\n  <div class="ul7e0yt">');
  h = must(h, /<button class="uqjpc7y">All<\/button>\s*<button class="u10caeml">Warnings<\/button>\s*<button class="u10caeml">Errors<\/button>/,
    '<button class="uqjpc7y" type="button" data-filter="all">All</button>\n          <button class="u10caeml" type="button" data-filter="denied">Denied</button>');
  h = must(h, /<span class="u1a0gljm"><span class="u1kdw91j"><\/span>Live<\/span>/,
    '<button class="u10caeml" type="button" id="refresh">Refresh</button>');
  h = must(h, /<div class="m u1nq9gm">[\s\S]*?<\/div>\s*<\/section>\s*<aside/,
    '<div class="m u1nq9gm" id="rows" role="log"></div>\n    </section>\n    <aside');
  h = h.replace('ERRORS TODAY</div>\n        <div class="d u16pwzgy">12</div>', 'DENIED</div>\n        <div class="d u16pwzgy" id="n-denied">–</div>');
  h = h.replace('WARNINGS</div>\n        <div class="d u16pwzgy">38</div>', 'ENTRIES</div>\n        <div class="d u16pwzgy" id="n-all">–</div>');
  h = must(h, /(<div class="d u6iwzvg">Top IPs<\/div>)[\s\S]*?(<\/section>\s*<\/aside>)/, '$1\n        <div id="ips"></div>\n      $2');
  fs.writeFileSync(path.join(DST, 'logs.html'), shell(h, 'JosJis · Logs', 'util.js,logs.js'));
}

// ---- Settings ------------------------------------------------------------
{
  let h = nav(fs.readFileSync(path.join(SRC, 'PanelSettings.html'), 'utf8'));
  h = h.replace(/<a class="(ugrwx59)" href="[^"]*">([^<]+)<\/a>/g, '<span class="$1 soon" aria-disabled="true">$2</span>');
  h = must(h, /<a class="uum52i2" href="[^"]*">General<\/a>/, '<span class="uum52i2">General</span>');
  h = must(h, /<div class="d u19j1utx">8888<\/div>/, '<div class="d u19j1utx" id="port">–</div>');
  h = must(h, /<div class="d uympujk">Valid<br>62 days<\/div>/, '<div class="d uympujk" id="https">–</div>');
  h = must(h, /\s*<button class="u1bcfyd9">Invite user<\/button>/, '');
  h = must(h, /<div class="uxo8dfj">[\s\S]*?<\/section>/, '<div id="users"></div>\n      </section>');
  h = must(h, /<div class="uadn6j6">[\s\S]*?<\/section>/, '<div id="recent"></div>\n      </section>');
  fs.writeFileSync(path.join(DST, 'settings.html'), shell(h, 'JosJis · Settings', 'util.js,settings.js'));
}

// ---- Components ----------------------------------------------------------
{
  let h = nav(fs.readFileSync(path.join(SRC, 'PanelComponents.html'), 'utf8'));
  h = must(h, /<span class="umi4u2l">Profile: Large · 8 GB<\/span>\s*<span class="u1b29gzr">~1\.2 of 8 GB<\/span>/,
    '<span class="umi4u2l">Distribution packages</span>\n      <span class="u1b29gzr" id="ram">–</span>');
  h = h.replace('<div class="d u1sp4o11">Installed</div>', '<div class="d u1sp4o11">Available</div>');
  h = must(h, /\s*<a class="u1aktebo" href="[^"]*">Add component<\/a>/, '');
  h = must(h, /<div class="uxxsd35">[\s\S]*?<\/section>\s*<section class="u2gocps">[\s\S]*?<\/section>/,
    '<div id="list"></div>\n    </section>\n    <section class="u2gocps" id="task"></section>');
  fs.writeFileSync(path.join(DST, 'components.html'), shell(h, 'JosJis · Components', 'util.js,components.js'));
}
console.log('livepages: ok');
