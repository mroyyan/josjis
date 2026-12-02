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


// ---- Dark theme ----------------------------------------------------------
// The designs exist as light and dark screens whose class names differ. The
// transforms below were written against the light class names, so each dark
// screen is first translated to light names, wired, and translated back. The
// two vocabularies are aligned by walking both screens' tag sequences.
const THEME_PAGES = ['Security', 'Checklist', 'Permissions', 'Setup', 'Login', 'Dash', 'Logs', 'Settings', 'Components', 'Sites', 'AddSite', 'Tokens', 'Databases', 'NewDb', 'Env', 'Deploy', 'AddGit'];
const tagsOf = (h) => [...h.matchAll(/<([a-zA-Z][\w-]*)([^>]*)>/g)].map((m) => ({ tag: m[1], cls: ((/class="([^"]*)"/.exec(m[2]) || [])[1] || '').split(/\s+/).filter(Boolean) }));

function align(a, b) { // LCS of tag names
  const n = a.length, m = b.length;
  const dp = Array.from({ length: n + 1 }, () => new Uint16Array(m + 1));
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--)
    dp[i][j] = a[i].tag === b[j].tag ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
  const pairs = [];
  let i = 0, j = 0;
  while (i < n && j < m) {
    if (a[i].tag === b[j].tag && dp[i][j] === dp[i + 1][j + 1] + 1) { pairs.push([i, j]); i++; j++; }
    else if (dp[i + 1][j] >= dp[i][j + 1]) i++; else j++;
  }
  return pairs;
}

const l2d = new Map();
const lightOf = new Map(); // page -> html of the dark screen written with light class names

for (const p of THEME_PAGES) {
  const lf = path.join(SRC, `Panel${p}.html`), df = path.join(SRC, `Panel${p}Dark.html`);
  if (!fs.existsSync(lf) || !fs.existsSync(df)) continue;
  const darkHtml = fs.readFileSync(df, 'utf8');
  const L = tagsOf(fs.readFileSync(lf, 'utf8')), D = tagsOf(darkHtml);
  const lightFor = new Map(); // dark element index -> light class list
  for (const [i, j] of align(L, D)) {
    if (L[i].cls.length !== D[j].cls.length) continue;
    lightFor.set(j, L[i].cls);
    L[i].cls.forEach((x, k) => {
      const y = D[j].cls[k];
      if (x === y) return;
      if (l2d.has(x) && l2d.get(x) !== y) throw new Error(`theme class ${x} maps to both ${l2d.get(x)} and ${y}`);
      l2d.set(x, y);
    });
  }
  // Rewrite each dark element's class list to its light counterpart, by position.
  let idx = 0;
  lightOf.set(p, darkHtml.replace(/<([a-zA-Z][\w-]*)([^>]*)>/g, (m, tag, rest) => {
    const cls = lightFor.get(idx++);
    if (!cls || !/class="[^"]*"/.test(rest)) return m;
    return `<${tag}${rest.replace(/class="[^"]*"/, `class="${cls.join(' ')}"`)}>`;
  }));
}
const toDark = (text) => text.replace(/[A-Za-z][\w-]{2,}/g, (t) => l2d.get(t) ?? t);

// A dark screen, written with light class names and light link targets.
const screen = (name) => lightOf.get(name).replace(/(Panel\w+?)Dark\.html/g, '$1.html');

// Hand written scripts and styles use light names too.
fs.mkdirSync(DST, { recursive: true });
for (const f of fs.readdirSync('tools/src')) {
  fs.writeFileSync(path.join(DST, f), toDark(fs.readFileSync(path.join('tools/src', f), 'utf8')));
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
  return toDark(html).replace(/\n{3,}/g, '\n\n');
}

const ROUTES = { 'PanelDash.html': '/', 'PanelLogs.html': '/logs', 'PanelSettings.html': '/settings', 'PanelComponents.html': '/components', 'PanelSites.html': '/sites', 'PanelSettings.html': '/settings', 'PanelTokens.html': '/tokens', 'PanelDatabases.html': '/databases', 'PanelTasks.html': '/backups', 'PanelSecurity.html': '/security', 'PanelAddSite.html': '/sites/new', 'PanelDocker.html': '/docker', 'PanelFiles.html': '/files' };

// Pages that exist are links; the rest of the tabs are shown but disabled.
function nav(h) {
  h = h.replace(/<a class="(uet4i4|u1f364pg)" href="(Panel\w+\.html)">([^<]+)<\/a>/g, (m, cls, file, text) =>
    ROUTES[file]
      ? `<a class="${cls}" href="${ROUTES[file]}">${text}</a>`
      : `<span class="${cls} soon" aria-disabled="true" title="Not available yet">${text}</span>`);
  h = h.replace('href="/backups">Tasks</a>', 'href="/backups">Backups</a>');
  h = must(h, /<a class="u1v3jtza" href="PanelLogin\.html" aria-label="Sign out">([\s\S]*?)<\/a>/,
    '<button class="u1v3jtza iconbtn" type="button" id="logout" aria-label="Sign out">$1</button>');
  h = h.replace(/<span class="([^"]*)">Server Panel<\/span>/, '<span class="$1" id="ver">Server Panel</span>');
  return h.replace(/<button class="u8fich7">\s*<span class="ucubldv"><\/span>sg-vps-01\s*<\/button>/,
    '<button class="u8fich7" type="button" tabindex="-1"><span class="ucubldv"></span><span id="host">server</span></button>');
}

// The Add website screen has no navigation bar.
const nav2 = (h) => h;

// ---- Sign in -------------------------------------------------------------
{
  let h = screen('Login');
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
  let h = screen('Dash');
  h = nav(h);
  // Headline facts
  h = must(h, /<span class="umi4u2l">Ubuntu 24\.04<\/span>/, '<span class="umi4u2l" id="who">…</span>');
  h = must(h, /<span class="umi4u2l">Uptime 42 days<\/span>/, '<span class="umi4u2l" id="uptime">Uptime …</span>');
  h = must(h, /<span class="u1b29gzr">Self-hosted<\/span>/, '<span class="u1b29gzr" id="load">Load …</span>');
  h = must(h, /<h1 class="d u305g2u">All systems<br><span class="ucad0bd">running smooth\.<\/span><\/h1>/,
    '<h1 class="d u305g2u" id="headline">Checking<br><span class="ucad0bd">your server.</span></h1>');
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
      <div class="ul2ch3r"><a class="uo055rb setuplink" href="/setup">Nothing installed yet. Choose what to install \u2192</a></div>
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
  let h = nav(screen('Logs'));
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
  let h = nav(screen('Settings'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">API tokens<\/a>/, '<a class="ugrwx59" href="/tokens">API tokens</a>');
  h = h.replace(/<a class="(ugrwx59)" href="[^"]*">Approvals<\/a>/g, '<a class="$1" href="/account">Account</a>');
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
  let h = nav(screen('Components'));
  h = must(h, /<span class="umi4u2l">Profile: Large · 8 GB<\/span>\s*<span class="u1b29gzr">~1\.2 of 8 GB<\/span>/,
    '<span class="umi4u2l">Distribution packages</span>\n      <span class="u1b29gzr" id="ram">–</span>');
  h = h.replace('<div class="d u1sp4o11">Installed</div>', '<div class="d u1sp4o11">Available</div>');
  h = must(h, /\s*<a class="u1aktebo" href="[^"]*">Add component<\/a>/, '');
  h = must(h, /<div class="uxxsd35">[\s\S]*?<\/section>\s*<section class="u2gocps">[\s\S]*?<\/section>/,
    '<div id="list"></div>\n    </section>\n    <section class="u2gocps" id="task"></section>');
  fs.writeFileSync(path.join(DST, 'components.html'), shell(h, 'JosJis · Components', 'util.js,components.js'));
}

// ---- Backups -------------------------------------------------------------
{
  let h = nav(screen('Components'));
  // The Components screen is the model; the Backups tab is the active one here.
  h = h.replace('class="uet4i4" href="/components"', 'class="u1f364pg" href="/components"').replace('class="u1f364pg" href="/backups"', 'class="uet4i4" href="/backups"');
  h = must(h, /<h1 class="d u305g2u">Components\.<\/h1>/, '<h1 class="d u305g2u">Backups.</h1>');
  h = must(h, /<span class="umi4u2l">Profile: Large · 8 GB<\/span>\s*<span class="u1b29gzr">~1\.2 of 8 GB<\/span>/,
    '<span class="umi4u2l">Encrypted · XChaCha20-Poly1305</span>\n      <span class="u1b29gzr" id="count">–</span>');
  h = h.replace('<div class="d u1sp4o11">Installed</div>', '<div class="d u1sp4o11">Backups</div>');
  h = must(h, /\s*<a class="u1aktebo" href="[^"]*">Add component<\/a>/, '');
  h = must(h, /<div class="uxxsd35">[\s\S]*?<\/section>\s*<section class="u2gocps">[\s\S]*?<\/section>/,
    '<div id="list"></div>\n    </section>\n    <section class="u2gocps" id="task"></section>');
  fs.writeFileSync(path.join(DST, 'backups.html'), shell(h, 'JosJis · Backups', 'util.js,backups.js'));
}

// ---- Security (firewall) -------------------------------------------------
{
  let h = nav(screen('Security'));
  h = must(h, /<a class="([^"]*)" href="PanelSecurity\.html">Firewall<\/a>/, '<span class="$1">Firewall</span>');
  h = h.replace(/href="PanelChecklist\.html"/, 'href="/security/hardening"');
  h = h.replace(/href="PanelPermissions\.html"/, 'href="/security/permissions"');
  h = must(h, /<div class="d ([^"]*)">Active<\/div>/, '<div class="d $1" id="fw-state">–</div>');
  h = must(h, /<div class="([^"]*)">Default deny · \d+ rules<\/div>/, '<div class="$1" id="fw-sub"></div>');
  h = must(h, /CROWDSEC BANS<\/div>\s*<div class="d ([^"]*)">47<\/div>/, 'PENDING CHANGE</div>\n          <div class="d $1" id="pend">None</div>');
  h = must(h, /<div class="d ([^"]*)">2222<\/div>/, '<div class="d $1" id="ssh">–</div>');
  h = must(h, /<button class="([^"]*)">Add rule<\/button>/, '<button class="$1" type="button" id="add-open">Add rule</button>');
  h = must(h, /<div class="[^"]*">\s*<span class="m [^"]*">2222<\/span>[\s\S]*?<\/section>\s*<section class="[^"]*">\s*<div class="[^"]*">\s*<div class="d [^"]*">Recent SSH attempts<\/div>[\s\S]*?<\/section>/,
    `<form class="fwform" id="add" novalidate hidden>
          <div id="proto" class="fwproto"></div>
          <input class="field" id="port" inputmode="numeric" placeholder="Port" autocomplete="off" required>
          <input class="field" id="source" placeholder="From (empty = anywhere), e.g. 203.0.113.0/24" autocomplete="off" spellcheck="false">
          <input class="field" id="label" placeholder="Label, e.g. HTTPS" maxlength="40" autocomplete="off" required>
          <input class="field" id="code" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <button class="field submit go" type="submit" id="go">Allow</button>
        </form>
        <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
        <div id="banner" class="fwbanner" hidden></div>
        <div id="rules"></div>
      </section>`);
  fs.writeFileSync(path.join(DST, 'security.html'), shell(h, 'JosJis · Security', 'util.js,firewall.js'));
}


// ---- Sites ---------------------------------------------------------------
{
  let h = nav(screen('Sites'));
  h = must(h, /<a class="uum52i2" href="[^"]*">Websites<\/a>/, '<span class="uum52i2">Websites</span>');
  h = h.replace(/<a class="(ugrwx59)" href="[^"]*">([^<]+)<\/a>/g, '<span class="$1 soon" aria-disabled="true">$2</span>');
  h = must(h, /<a class="u1f1h5lv" href="[^"]*">/, '<a class="u1f1h5lv" href="/sites/new">');
  h = must(h, /<div class="d u1t0gnf0">8<\/div>/, '<div class="d u1t0gnf0" id="n-sites">–</div>');
  h = must(h, /REQUESTS TODAY<\/div>\s*<div class="d u1t0gnf0">128k<\/div>/, 'PROXY SITES</div>\n      <div class="d u1t0gnf0" id="n-proxy">–</div>');
  h = must(h, /SSL EXPIRING SOON<\/div>\s*<div class="uxqia70"><div class="d u1t0gnf0">1<\/div><div class="u1ct3yx3">[^<]*<\/div><\/div>/,
    'STATIC SITES</div>\n      <div class="d u1t0gnf0" id="n-static">–</div>');
  h = must(h, /AUTO-RENEW \(LET'S ENCRYPT\)/, 'HTTPS CERTIFICATES');
  h = must(h, /(HTTPS CERTIFICATES<\/div>\s*<div class="d u14gvfhl")>[^<]*<\/div>/, '$1 id="n-https">–</div>');
  h = must(h, /<div class="u17z4wwy">[\s\S]*?<\/section>/, '<div id="sites"></div>\n  </section>');
  fs.writeFileSync(path.join(DST, 'sites.html'), shell(h, 'JosJis · Websites', 'util.js,sites.js,wpinstall.js,addsite.js'));
}


// ---- API tokens ----------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<a class="ugrwx59" href="/settings">General</a>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<span class="uum52i2">API tokens</span>');
  h = h.replace(/<a class="(ugrwx59)" href="[^"]*">Approvals<\/a>/, '<a class="$1" href="/account">Account</a>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="new-token" hidden>');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u" id="token-out"></div>');
  h = must(h, /<button class="umt1izg">Copy token<\/button>/, '<button class="umt1izg" type="button" id="copy">Copy token</button>');
  h = must(h, /Sensitive actions become approval requests that need your 2FA\./, 'Tokens cannot run administrator or second-factor actions.');
  h = must(h, /Every call is written to the audit log with the token name and IP\./, 'Every change made with a token is written to the audit log.');
  h = must(h, /<button class="ua7n98">Create new token<\/button>/, `<form id="create" class="tform" novalidate>
          <input class="field" id="tname" name="name" placeholder="Token name" maxlength="40" autocomplete="off" required>
          <div id="scopes" class="scopes"></div>
          <div id="days" class="scopes"></div>
          <input class="field" id="tcode" name="code" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="submit" id="go">Create new token</button>
        </form>`);
  h = must(h, />IP LIMIT</, '>OWNER<');
  h = must(h, /<div class="unv2gwg">[\s\S]*?<\/section>/, '<div id="tokens"></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'tokens.html'), shell(h, 'JosJis · API tokens', 'util.js,tokens.js'));
}


// ---- Account -------------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<a class="ugrwx59" href="/settings">General</a>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<a class="ugrwx59" href="/tokens">API tokens</a>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<span class="uum52i2">Account</span>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Your<br><span class="$1">account.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="new-token" hidden>');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'SHOWN ONCE · SAVE IT NOW');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="token-out"></div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, 'Only hashes are stored, so this cannot be shown again.');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>CHANGE PASSWORD<');
  h = must(h, /(>CHANGE PASSWORD<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <form id="pw" class="tform" novalidate>
          <input class="field" id="cur" type="password" autocomplete="current-password" placeholder="Current password" required>
          <input class="field" id="new" type="password" autocomplete="new-password" placeholder="New password (12+ characters)" required>
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="submit" id="go">Change password</button>
          <input class="field" id="rcode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code (for new recovery codes)">
          <button class="ua7n98 submit" type="button" id="regen">New recovery codes</button>
        </form>`);
  h = must(h, />Active tokens</, '>Sessions<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, '<div id="sessions"></div>\n      <div class="d uj1upkj" id="users-head" hidden>Users</div>\n      <div id="users" hidden></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'account.html'), shell(h, 'JosJis · Account', 'util.js,account.js'));
}


// ---- Security (hardening checklist, agent permissions) -------------------
{
  const tabs = (h) => h.replace(/href="PanelSecurity\.html"/, 'href="/security"').replace(/href="PanelChecklist\.html"/, 'href="/security/hardening"').replace(/href="PanelPermissions\.html"/, 'href="/security/permissions"');
  let h = tabs(nav(screen('Checklist')));
  h = must(h, /<div class="d u14kl7b">82<\/div>/, '<div class="d u14kl7b" id="score">–</div>');
  h = must(h, /<div class="u1bm5ia6">[^<]*<\/div>/, '<div class="u1bm5ia6" id="score-note"></div>');
  h = must(h, /<div class="d ui86h7f">[^<]*<\/div>/, '<div class="d ui86h7f" id="checked">–</div>');
  h = must(h, /<button class="u1clzozv">Run again<\/button>/, '<button class="u1clzozv" type="button" id="rerun">Run again</button>');
  h = must(h, /<div class="u14z0054">[\s\S]*?<\/section>/, '<div id="checks"></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'hardening.html'), shell(h, 'JosJis · Hardening', 'util.js,hardening.js'));

  h = tabs(nav(screen('Permissions')));
  h = must(h, /<div class="d u1qdceo2">\d+<\/div>/, '<div class="d u1qdceo2" id="n-actions">–</div>');
  h = must(h, /USED, 30 D/, 'EFFECT');
  h = must(h, /<div class="u6jl1mm">[\s\S]*?<\/section>/, '<div id="perms"></div>\n  </section>');
  fs.writeFileSync(path.join(DST, 'permissions.html'), shell(h, 'JosJis · Agent permissions', 'util.js,permissions.js'));
}


// ---- Updates -------------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<a class="ugrwx59" href="/settings">General</a>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<a class="ugrwx59" href="/tokens">API tokens</a>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<a class="ugrwx59" href="/account">Account</a>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Stay<br><span class="$1">current.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="ver-box">');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'INSTALLED VERSION');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="cur">–</div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, '<span id="latest">Not checked yet.</span>');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>UPDATE<');
  h = must(h, /(>UPDATE<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <div class="tform">
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="button" id="check">Check for updates</button>
          <input class="field" id="ucode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code (to install or roll back)">
          <button class="ua7n98 submit" type="button" id="install" hidden>Install update</button>
          <button class="ua7n98 submit" type="button" id="rollback" hidden>Roll back to the previous version</button>
        </div>`);
  h = must(h, />Active tokens</, '>How updates stay safe<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, '<div id="steps"></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'updates.html'), shell(h, 'JosJis · Updates', 'util.js,updates.js'));
}


// ---- Notifications -------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<a class="ugrwx59" href="/settings">General</a>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<a class="ugrwx59" href="/tokens">API tokens</a>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<a class="ugrwx59" href="/account">Account</a>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Hear about<br><span class="$1">problems.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="ver-box">');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'WEBHOOK');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="hookhost">Not set</div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, 'The address is stored encrypted and is never shown again.');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>WEBHOOK ADDRESS<');
  h = must(h, /(>WEBHOOK ADDRESS<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <form id="hook" class="tform" novalidate>
          <input class="field" id="url" type="password" autocomplete="off" spellcheck="false" placeholder="https://hooks.example.com/..." required>
          <input class="field" id="ncode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="submit" id="save">Save webhook</button>
          <button class="ua7n98 submit" type="button" id="test">Send a test message</button>
          <button class="ua7n98 submit" type="button" id="clear">Remove webhook</button>
        </form>`);
  h = must(h, />Active tokens</, '>What you will be told<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, '<div id="events"></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'notifications.html'), shell(h, 'JosJis · Notifications', 'util.js,notifications.js'));
}


// ---- Site files ----------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<a class="ugrwx59" href="/sites">Sites</a>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<span class="uum52i2" id="site">Files</span>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<a class="ugrwx59" id="back" href="/sites">Back to site</a>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Site<br><span class="$1">files.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="ver-box">');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'FOLDER');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="cwd">/</div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, 'PHP and static sites. Files stay inside the site folder; links that point elsewhere are refused. On a static site you edit the live release: the next deploy replaces it.');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>ACTIONS<');
  h = must(h, /(>ACTIONS<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <div class="tform">
          <input class="field" id="fcode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code (valid 5 minutes)">
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="button" id="up">Up one folder</button>
          <input class="field" id="newname" placeholder="Name for a new file or folder" maxlength="100" autocomplete="off" spellcheck="false">
          <button class="ua7n98 submit" type="button" id="newfile">New file</button>
          <button class="ua7n98 submit" type="button" id="mkdir">New folder</button>
          <input class="field" id="upl" type="file">
          <button class="ua7n98 submit" type="button" id="upbtn">Upload (up to 256 KB)</button>
        </div>`);
  h = must(h, />Active tokens</, '>Contents<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, `<div id="list"></div>
      <div id="editor" hidden>
        <div class="d uj1upkj" id="etitle">Editing</div>
        <textarea class="etext" id="etext" spellcheck="false" autocomplete="off" autocapitalize="off"></textarea>
        <div class="dbrow"><button class="ua7n98 submit" type="button" id="esave">Save</button><button class="ua7n98 submit" type="button" id="eclose">Close</button></div>
      </div>
    </section>`);
  fs.writeFileSync(path.join(DST, 'files.html'), shell(h, 'JosJis · Site files', 'util.js,files.js'));
}


// ---- Docker --------------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<span class="ugrwx59"></span>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<span class="uum52i2">Containers</span>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<span class="ugrwx59"></span>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Run<br><span class="$1">containers.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="ver-box">');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'DOCKER');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="dstate">–</div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, 'Containers publish on 127.0.0.1 only, with no volumes and no privileges. Put a site in front to expose one.');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>NEW CONTAINER<');
  h = must(h, /(>NEW CONTAINER<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <form id="run" class="tform" novalidate>
          <input class="field" id="cname" placeholder="Name, e.g. cache" maxlength="40" autocomplete="off" spellcheck="false" required>
          <input class="field" id="cimage" placeholder="Image, e.g. redis:7" maxlength="200" autocomplete="off" spellcheck="false" required>
          <input class="field" id="hport" inputmode="numeric" placeholder="Host port on 127.0.0.1 (optional)" autocomplete="off">
          <input class="field" id="cport" inputmode="numeric" placeholder="Container port (with a host port)" autocomplete="off">
          <input class="field" id="cmem" inputmode="numeric" placeholder="Memory limit in MB (default 256)" autocomplete="off">
          <textarea class="etext esmall" id="cenv" placeholder="Environment, one KEY=value per line" spellcheck="false"></textarea>
          <input class="field" id="ccode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="submit" id="go">Start container</button>
        </form>`);
  h = must(h, />Active tokens</, '>Containers<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, `<div id="list"></div>
      <div id="logbox" hidden>
        <div class="d uj1upkj" id="logtitle">Log</div>
        <pre class="etext elog" id="logtext"></pre>
      </div>
    </section>`);
  fs.writeFileSync(path.join(DST, 'docker.html'), shell(h, 'JosJis · Docker', 'util.js,docker.js'));
}


// ---- Servers -------------------------------------------------------------
{
  let h = nav(screen('Tokens'));
  h = must(h, /<a class="ugrwx59" href="[^"]*">General<\/a>/, '<span class="ugrwx59"></span>');
  h = must(h, /<a class="uum52i2" href="[^"]*">API tokens<\/a>/, '<span class="uum52i2">Servers</span>');
  h = must(h, /<a class="ugrwx59" href="[^"]*">Approvals<\/a>/, '<span class="ugrwx59"></span>');
  h = must(h, /API<br><span class="([^"]*)">tokens\.<\/span>/, 'Many<br><span class="$1">servers.</span>');
  h = must(h, /<section class="u135sa64">/, '<section class="u135sa64" id="ver-box">');
  h = must(h, /NEW TOKEN · COPY IT NOW/, 'THIS PANEL\'S FINGERPRINT');
  h = must(h, /<div class="m uev965u">[^<]*<\/div>/, '<div class="m uev965u secret" id="pfp">–</div>');
  h = must(h, /This secret is shown once\. Only its hash is stored\./, 'Authorize it on the other server: sudo -u josjis josjis relay-authorize FINGERPRINT main-panel');
  h = must(h, /\s*<button class="umt1izg">Copy token<\/button>/, '');
  h = must(h, />TOKEN RULES</, '>ADD A SERVER<');
  h = must(h, /(>ADD A SERVER<\/div>)[\s\S]*?<button class="ua7n98">Create new token<\/button>/, `$1
        <form id="add" class="tform" novalidate>
          <input class="field" id="sname" placeholder="Name, e.g. web2" maxlength="31" autocomplete="off" spellcheck="false" required>
          <input class="field" id="saddr" placeholder="Address, e.g. 10.0.0.3:7443" autocomplete="off" spellcheck="false" required>
          <input class="field" id="sfp" placeholder="Server fingerprint (from josjis relay-info there)" autocomplete="off" spellcheck="false" required>
          <input class="field" id="scode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
          <button class="ua7n98 submit" type="submit" id="go">Add server</button>
        </form>`);
  h = must(h, />Active tokens</, '>Servers you manage<');
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">NAME<\/span>[\s\S]*?<\/section>/, '<div id="list"></div>\n    </section>');
  fs.writeFileSync(path.join(DST, 'servers.html'), shell(h, 'JosJis · Servers', 'util.js,servers.js'));
}



// ---- Databases -----------------------------------------------------------
{
  let h = nav(screen('Databases'));
  h = must(h, /<a class="u1f1h5lv" href="[^"]*">Add database/, '<a class="u1f1h5lv" href="#create" id="open-create">Add database');
  h = must(h, /<div class="u1m2uw6r">[\s\S]*?<\/section>\s*<\/div>\s*<section class="u14fbvm1">/,
    `<section class="u14fbvm1 dbform" id="create-box" hidden>
    <form id="create" class="dbrow" novalidate>
      <input class="field" id="dbname" placeholder="database_name" maxlength="32" autocomplete="off" spellcheck="false" required>
      <div id="engine" class="scopes dbpick"></div>
      <input class="field" id="dbcode" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
      <button class="ua7n98 submit" type="submit" id="go">Create</button>
    </form>
    <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>
    <div class="secret" id="secret" hidden></div>
  </section>
  <section class="u14fbvm1">`);
  h = must(h, />LAST BACKUP</, '>CREATED<');
  h = must(h, /<div class="uhe3d3w">[\s\S]*?<\/section>/, '<div id="dbs"></div>\n  </section>');
  fs.writeFileSync(path.join(DST, 'databases.html'), shell(h, 'JosJis · Databases', 'util.js,databases.js'));
}

// ---- Environment variables (per site) ------------------------------------
{
  let h = nav(screen('Env'));
  h = must(h, /<a class="([^"]*)" href="PanelSites\.html">Websites<\/a>/, '<a class="$1" href="/sites">Websites</a>');
  h = must(h, /<a class="([^"]*)" href="PanelDeploy\.html">Deployments<\/a>/, '<a class="$1" id="deploy-link" href="/sites">Deployments</a>');
  h = must(h, /<a class="([^"]*)" href="PanelEnv\.html">Environment<\/a>/, '<span class="$1">Environment</span>');
  h = must(h, /<div class="(m [^"]*)">shop\.example\.com<\/div>/, '<div class="$1" id="site"></div>');
  h = must(h, /<div class="(d [^"]*)">\d+ variables<\/div>/, '<div class="$1" id="count">–</div>');
  h = must(h, /The API can set a value but never read it back\./, 'The API can set a value but never read it back.');
  h = must(h, /<div class="[^"]*">\s*<span class="m [^"]*">DATABASE_URL<\/span>[\s\S]*?(<div class="[^"]*">\s*<input class="m [^"]*" aria-label="Variable name")/,
    '<div id="vars"></div>\n      $1');
  h = must(h, /<div class="([^"]*)">(\s*<input class="m [^"]*" aria-label="Variable name" placeholder="NAME">\s*<input class="(m [^"]*)" aria-label="Variable value" placeholder="value \(write-only\)">\s*)<button class="([^"]*)">Add<\/button>\s*<\/div>/,
    '<form class="$1" id="add" novalidate>$2<input class="$3" id="code" aria-label="Authenticator code" inputmode="numeric" autocomplete="one-time-code" placeholder="2FA code"><button class="$4 submit" type="submit" id="go">Add</button></form>\n      <div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>');
  h = h.replace(/<input class="(m [^"]*)" aria-label="Variable name" placeholder="NAME">/, '<input class="$1" id="vname" aria-label="Variable name" placeholder="NAME" autocomplete="off" spellcheck="false" required>');
  h = h.replace(/<input class="(m [^"]*)" aria-label="Variable value" placeholder="value \(write-only\)">/, '<input class="$1" id="vvalue" aria-label="Variable value" placeholder="value (write-only)" autocomplete="off" spellcheck="false" required>');
  fs.writeFileSync(path.join(DST, 'env.html'), shell(h, 'JosJis · Environment', 'util.js,env.js'));
}

// ---- Deployments (per site) ----------------------------------------------
{
  let h = nav(screen('Deploy'));
  h = must(h, /<a class="([^"]*)" href="PanelSites\.html">Websites<\/a>/, '<a class="$1" href="/sites">Websites</a>');
  h = must(h, /<a class="([^"]*)" href="PanelDeploy\.html">Deployments<\/a>/, '<span class="$1">Deployments</span>');
  h = must(h, /<a class="([^"]*)" href="PanelEnv\.html">Environment<\/a>/, '<a class="$1" id="env-link" href="/sites">Environment</a>');
  h = must(h, /<div class="(m [^"]*)">shop\.example\.com · main<\/div>/, '<div class="$1" id="site"></div>');
  h = must(h, /<button class="([^"]*)">Deploy now/, '<button class="$1" type="button" id="deploy-open">Deploy now');
  // Left column: the form, the deploy key and a log replace the build stepper.
  h = must(h, /<div class="[^"]*">\s*<span class="[^"]*">Clone[\s\S]*?<span class="[^"]*">Live<\/span>\s*<\/div>\s*<div class="m [^"]*">[\s\S]*?<\/div>\s*<\/section>/,
    `<form class="dform" id="deploy" novalidate hidden>
        <input class="field" id="repo" placeholder="https://github.com/owner/repo.git or git@github.com:owner/repo.git" autocomplete="off" spellcheck="false" required>
        <div class="drow">
          <input class="field" id="ref" placeholder="Branch or tag (main)" value="main" autocomplete="off" spellcheck="false" required>
          <input class="field" id="dir" placeholder="Folder to publish (optional, e.g. dist)" autocomplete="off" spellcheck="false">
        </div>
        <div class="drow">
          <input class="field" id="code" inputmode="numeric" autocomplete="one-time-code" placeholder="Authenticator code" required>
          <button class="field submit go" type="submit" id="go">Deploy</button>
        </div>
      </form>
      <div class="m dlog" id="log" role="log" aria-live="polite"></div>
      <div class="dkey"><button class="field submit" type="button" id="logs-btn">Show app logs</button><button class="field submit" type="button" id="key-btn">Show deploy key</button><div class="m dkeyout" id="key-out" hidden></div></div>
    </section>`);
  h = must(h, /<div class="u1ji4um5">BUILDING<\/div>\s*<div class="(d [^"]*)">[^<]*<\/div>\s*<div class="([^"]*)">[^<]*<\/div>\s*<div class="[^"]*"><div class="[^"]*"><\/div><\/div>/,
    '<div class="u1ji4um5">LIVE NOW</div>\n        <div class="$1" id="live">–</div>\n        <div class="$2" id="live-sub"></div>');
  h = must(h, /(<div class="d [^"]*">Releases<\/div>)\s*<div class="[^"]*">[\s\S]*?<\/section>/, '$1\n        <div id="releases"></div>\n      </section>');
  fs.writeFileSync(path.join(DST, 'deployments.html'), shell(h, 'JosJis · Deployments', 'util.js,deployments.js'));
}


// ---- First-run setup -----------------------------------------------------
{
  let h = screen('Setup');
  h = h.replace('Every config change is shown as a diff before it is applied.', 'MariaDB, PostgreSQL and Redis are tuned to fit this server when they are installed.');
  h = must(h, /<nav class="([^"]*)" aria-label="Setup steps">[\s\S]*?<\/nav>/,
    '<nav class="$1" aria-label="Setup steps"><span class="u172j2rp">1  Choose</span><span class="u1v8y42p">2  Install</span></nav>');
  h = must(h, /<span class="m ([^"]*)">127\.0\.0\.1:8888 · via SSH tunnel<\/span>/, '<a class="m $1 backlink" href="/">‹ Dashboard</a>');
  h = must(h, /(<section class="u4ywtht">)[\s\S]*?(<\/section>\s*<aside)/, '$1<div id="cols" class="cols"></div>$2');
  h = must(h, /MEMORY BUDGET · 512 MB SERVER/, 'MEMORY BUDGET');
  h = must(h, /<div class="ufe566o">MEMORY BUDGET<\/div>/, '<div class="ufe566o" id="budget-title">MEMORY BUDGET</div>');
  h = must(h, /<div class="d u1t0gnf0">~110<span class="u1egknv7"> MB<\/span><\/div>/, '<div class="d u1t0gnf0"><span id="used">–</span><span class="u1egknv7"> MB</span></div>');
  h = must(h, /<div class="([^"]*)">\s*<span class="[^"]*"><\/span>\s*<span class="[^"]*"><\/span>\s*<span class="[^"]*"><\/span>\s*<\/div>[\s\S]*?<\/section>/, '<div class="$1" id="bar"></div>\n        <div id="rows"></div>\n      </section>');
  h = must(h, /<div class="d uympujk">Small<\/div>/, '<div class="d uympujk" id="profile">–</div>');
  h = must(h, /<a class="u170w5qn" href="[^"]*">[^<]*<\/a>\s*/, '<div class="u1qazhe3" id="msg" role="alert" aria-live="polite"></div>\n        ');
  h = must(h, /<a class="uf9wvk8" href="[^"]*">Continue\s*([\s\S]*?)<\/a>/, '<button class="uf9wvk8 submit" type="button" id="install">Install selected\n          $1</button>');
  fs.writeFileSync(path.join(DST, 'setup.html'), shell(h, 'JosJis · Setup', 'util.js,setup.js'));
}
// ---- Per-page stylesheets ------------------------------------------------
// ui.css holds the rules of every design screen. Each page only gets the rules
// whose classes it actually uses (in its HTML and its scripts).
function splitRules(css) {
  const out = [];
  let depth = 0, start = 0;
  for (let i = 0; i < css.length; i++) {
    const c = css[i];
    if (c === '{') depth++;
    else if (c === '}') {
      depth--;
      if (depth === 0) { out.push(css.slice(start, i + 1)); start = i + 1; }
    }
  }
  return out.map((r) => r.trim()).filter(Boolean);
}
const uiCss = fs.readFileSync(path.join(DST, 'ui', 'ui.css'), 'utf8');
const rules = splitRules(uiCss).map((r) => {
  const sel = r.slice(0, r.indexOf('{'));
  return { text: r, classes: [...sel.matchAll(/\.([A-Za-z_][\w-]*)/g)].map((m) => m[1]), atRule: sel.trim().startsWith('@') };
});
const words = (t) => new Set(t.match(/[A-Za-z_][\w-]*/g) || []);
const TABS = { 'settings.html': 'General', 'tokens.html': 'API tokens', 'account.html': 'Account', 'updates.html': 'Updates', 'notifications.html': 'Notifications' };
function settingsTabs(html, cur) {
  const items = [['General', '/settings'], ['API tokens', '/tokens'], ['Account', '/account'], ['Updates', '/updates'], ['Notifications', '/notifications']];
  const mk = ([n, href]) => (n === cur ? `<span class="u7fg5i4">${n}</span>` : `<a class="u2mi4wy" href="${href}">${n}</a>`);
  let i = 0;
  return html.replace(/<(a|span) class="(?:u2mi4wy|u7fg5i4)[^"]*"[^>]*>(?:General|API tokens|Approvals|Account)<\/\1>/g, () => {
    const out = mk(items[i]);
    i++;
    return i === 3 ? out + '\n        ' + mk(items[3]) + '\n        ' + mk(items[4]) : out;
  });
}
for (const f of fs.readdirSync(DST).filter((x) => x.endsWith('.html'))) {
  let html = fs.readFileSync(path.join(DST, f), 'utf8');
  if (TABS[f]) html = settingsTabs(html, TABS[f]);
  const used = words(html);
  for (const m of html.matchAll(/src="\/static\/([\w.-]+\.js)"/g)) {
    for (const w of words(fs.readFileSync(path.join(DST, m[1]), 'utf8'))) used.add(w);
  }
  const keep = rules.filter((r) => r.atRule || r.classes.every((c) => used.has(c)));
  const name = f.replace(/\.html$/, '.css');
  fs.writeFileSync(path.join(DST, 'ui', name), keep.map((r) => r.text).join('\n') + '\n');
  html = html.replace('href="/static/ui/ui.css"', `href="/static/ui/${name}"`);
  fs.writeFileSync(path.join(DST, f), html);
}
fs.rmSync(path.join(DST, 'ui', 'ui.css'));
console.log('livepages: ok');

// ---- One website's overview page -------------------------------------------
// Built from the websites page: same header, the content replaced.
{
  let h = fs.readFileSync(path.join(DST, 'sites.html'), 'utf8');
  h = h.replace(/<title>[^<]*<\/title>/, '<title>JosJis · Website</title>');
  h = h.replace(/(<\/header>)[\s\S]*?(<script src="\/static\/util\.js">)/, '$1\n\n  <div class="jj-ov" id="overview"></div>\n</div>\n\n$2');
  h = h.replace('<script src="/static/sites.js"></script>\n<script src="/static/wpinstall.js"></script>\n<script src="/static/addsite.js"></script>', '<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>');
  fs.writeFileSync(path.join(DST, 'site.html'), h);
}

// ---- Docker: a list of containers and a button, built on the websites page's frame ----
{
  let h = fs.readFileSync(path.join(DST, 'sites.html'), 'utf8');
  h = h.replace(/<title>[^<]*<\/title>/, '<title>JosJis · Docker</title>');
  h = h.replace(/(<a class="[^"]*" href="\/sites">Sites<\/a>)/, '$1');
  // Docker is the lit tab of the menu.
  h = h.replace(/<a class="uet4i4" href="\/sites">/, '<a class="u1mii5ma" href="/sites">').replace(/<a class="[^"]*" href="\/docker">/, '<a class="uet4i4" href="/docker">');
  h = h.replace(/(<\/header>)[\s\S]*?(<script src="\/static\/util\.js">)/, `$1
<script src="/static/router.js"></script>
<script src="/static/avatar.js"></script>

  <div class="u1axtysv">
    <h1 class="d u305g2u">Docker.</h1>
    <button type="button" class="u1vprjqd" id="run-open">Run container
      <span class="u2mdajo"><svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="#CFFF4A" stroke-width="2.8" stroke-linecap="round" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg></span>
    </button>
  </div>

  <section class="uql69ik jj-tablecard" id="dockercard">
    <div class="jj-trow jj-thead" id="dhead" hidden><span class="jj-tcell">Container</span><span class="jj-tcell">Status</span><span class="jj-tcell">Ports</span><span class="jj-tcell"></span></div>
    <div id="list"></div>
  </section>
</div>

$2`);
  h = h.replace('<script src="/static/sites.js"></script>\n<script src="/static/wpinstall.js"></script>\n<script src="/static/addsite.js"></script>', '<script src="/static/docker.js"></script>').replace('<script src="/static/sites.js"></script>', '<script src="/static/docker.js"></script>');
  fs.writeFileSync(path.join(DST, 'docker.html'), h);
}

// ---- Protection page of one website ------------------------------------------------
{
  let h = fs.readFileSync(path.join(DST, 'site.html'), 'utf8');
  h = h.replace('<title>JosJis · Website</title>', '<title>JosJis · Protection</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-prot" id="prot"></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/protect.js"></script>');
  fs.writeFileSync(path.join(DST, 'protect.html'), h);
}

// ---- WordPress page of one website -----------------------------------------------
{
  let h = fs.readFileSync(path.join(DST, 'site.html'), 'utf8');
  h = h.replace('<title>JosJis · Website</title>', '<title>JosJis · WordPress</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-wp" id="wp"></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/wordpress.js"></script>');
  fs.writeFileSync(path.join(DST, 'wordpress.html'), h);
}

// ---- File manager of one website ----------------------------------------------
{
  let h = fs.readFileSync(path.join(DST, 'site.html'), 'utf8');
  h = h.replace('<title>JosJis · Website</title>', '<title>JosJis · Site files</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="fm" id="fm"></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/files.js"></script>');
  fs.writeFileSync(path.join(DST, 'files.html'), h);
}

// ---- Things every page needs, in place before the scripts run ---------------------
// Anything that appears after the page has loaded pushes the rest around, so
// the fonts are preloaded and the account menu and the website bar get their
// room up front.
const FONTS = ['BricolageGrotesque-500-normal', 'DMSans-400-normal', 'DMMono-400-normal', 'DMMono-500-normal'];
for (const f of fs.readdirSync(DST)) {
  if (!f.endsWith('.html')) continue;
  const file = path.join(DST, f);
  let h = fs.readFileSync(file, 'utf8');
  if (!h.includes('/static/preload-fonts')) {
    h = h.replace('<link rel="stylesheet" href="/static/ui/fonts.css">', FONTS.map((n) => `<link rel="preload" as="font" type="font/woff2" crossorigin href="/static/ui/fonts/${n}.woff2">`).join('\n') + '\n<link rel="stylesheet" href="/static/ui/fonts.css">');
    h = h.replace('</head>', '<!-- /static/preload-fonts -->\n</head>');
  }
  // Files belong to a website (its Files tab); there is no separate Files entry in the menu.
  h = h.replace(/\s*<a class="[^"]*" href="\/files">Files<\/a>/, '');
  if (f === 'index.html' && !h.includes('id="ip"')) {
    h = h.replace('<span class="u1o4o49j" id="uptime">', '<button type="button" class="u1o4o49j jj-ipchip" id="ip" title="This server\'s address. Click to copy."><span id="ip-text">IP …</span><svg class="jj-copyicon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2.5"/><path d="M5 15V6a2 2 0 0 1 2-2h9"/></svg></button>\n      <span class="u1o4o49j" id="uptime">');
  }
  if (h.includes('id="logout"')) {
    if (!h.includes('jj-who-ph')) h = h.replace(/(<button class="[^"]*" type="button" id="logout")/, '<span class="jj-who-ph" id="jj-who-ph" aria-hidden="true"></span>\n    $1');
    const site = ['site.html', 'env.html', 'deployments.html', 'protect.html', 'files.html', 'wordpress.html'].includes(f);
    if (site && !h.includes('jj-sitebar')) h = h.replace('</header>', '</header>\n\n  <div class="jj-sitebar" id="jj-sitebar"></div>');
    // avatar.js runs right after the header (before the first paint of what follows) so the
    // account, server name and version come from the last visit and nothing pops in.
    if (!h.includes('/static/avatar.js')) {
      h = h.replace('</header>', '</header>\n<script src="/static/router.js"></script>\n<script src="/static/avatar.js"></script>');
      if (site) h = h.replace('</body>', '<script src="/static/sitenav.js"></script>\n</body>');
    }
  }
  fs.writeFileSync(file, h);
}
