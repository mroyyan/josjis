// The Uptime page (/uptime): monitors of sites and public hosts, 90-day bars,
// the public status page settings and incident notes.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'sites.html');
  if (!fs.existsSync(file) || !fs.existsSync('tools/src/uptime.js')) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace(/<title>[^<]*<\/title>/, '<title>Josjis · Uptime</title>');
  h = h.replace(/(<\/header>)[\s\S]*?(<script src="\/static\/util\.js">)/, `$1
<script src="/static/router.js"></script>
<script src="/static/avatar.js"></script>

  <div class="jj-pagehead"><h1 class="d u305g2u">Uptime.</h1></div>
  <div class="jj-ov jj-sec jj-comp-page jj-up" id="uptime"></div>
</div>

$2`);
  h = h.replace('<script src="/static/sites.js"></script>\n<script src="/static/wpinstall.js"></script>\n<script src="/static/addsite.js"></script>', '<script src="/static/uptime.js"></script>');
  if (!h.includes('/static/uptime.js')) throw new Error('uptime.mjs: sites.html changed; the page could not be derived');
  fs.writeFileSync(path.join(DST, 'uptime.html'), h);
}
