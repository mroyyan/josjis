// The Certificates page (/certificates): every site's certificate and when it
// expires, uploading one of your own, and the Cloudflare token for wildcards.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'sites.html');
  if (!fs.existsSync(file) || !fs.existsSync('tools/src/certificates.js')) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace(/<title>[^<]*<\/title>/, '<title>Josjis · Certificates</title>');
  h = h.replace(/(<\/header>)[\s\S]*?(<script src="\/static\/util\.js">)/, `$1
<script src="/static/router.js"></script>
<script src="/static/avatar.js"></script>

  <div class="jj-pagehead"><h1 class="d u305g2u">Certificates.</h1></div>
  <div class="jj-ov jj-sec jj-comp-page jj-certs" id="certs"></div>
</div>

$2`);
  h = h.replace('<script src="/static/sites.js"></script>\n<script src="/static/wpinstall.js"></script>\n<script src="/static/addsite.js"></script>', '<script src="/static/certificates.js"></script>');
  if (!h.includes('/static/certificates.js')) throw new Error('certificates.mjs: sites.html changed; the page could not be derived');
  fs.writeFileSync(path.join(DST, 'certificates.html'), h);
}
