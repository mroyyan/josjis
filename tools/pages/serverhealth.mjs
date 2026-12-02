// The Monitoring (/monitoring) and Server (/server) pages. Written by the server health feature.
// Both are built on the websites page's frame, each with its own title (the side menu has both).
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'sites.html');
  if (!fs.existsSync(file)) return;
  const PAGES = [
    ['monitoring.html', '/monitoring', 'Monitoring', 'monitoring.js', 'Josjis · Monitoring', 'mon'],
    ['server.html', '/server', 'Server', 'serverops.js', 'Josjis · Server', 'srv']
  ];
  for (const [out, , heading, script, title, id] of PAGES) {
    if (!fs.existsSync(path.join('tools/src', script))) continue;
    let h = fs.readFileSync(file, 'utf8');
    h = h.replace(/<title>[^<]*<\/title>/, `<title>${title}</title>`);
    h = h.replace(/<a class="uet4i4" href="\/sites">/, '<a class="u1mii5ma" href="/sites">').replace(/<a class="[^"]*" href="\/settings">/, '<a class="uet4i4" href="/settings">');
    h = h.replace(/(<\/header>)[\s\S]*?(<script src="\/static\/util\.js">)/, `$1
<script src="/static/router.js"></script>
<script src="/static/avatar.js"></script>

  <div class="jj-pagehead"><h1 class="d u305g2u">${heading}.</h1></div>
  <div class="jj-comp-page jj-sh" id="${id}"></div>
</div>

$2`);
    h = h.replace('<script src="/static/sites.js"></script>\n<script src="/static/wpinstall.js"></script>\n<script src="/static/addsite.js"></script>', `<script src="/static/${script}"></script>`);
    fs.writeFileSync(path.join(DST, out), h);
  }
}
