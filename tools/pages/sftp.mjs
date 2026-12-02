// The SFTP tab of a PHP website (/sites/{domain}/sftp). Written by the SFTP feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file)) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · SFTP</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-sftp" id="sftp" data-jj-page></div>');
  h = h.replace(/<script src="\/static\/wpinstall\.js"><\/script>\n<script src="\/static\/siteops\.js"><\/script>\n<script src="\/static\/site\.js"><\/script>(\n<script src="\/static\/oneclick\.js"><\/script>)?/, '<script src="/static/sftp.js"></script>');
  fs.writeFileSync(path.join(DST, 'sftp.html'), h);
  globalThis.JJ_SITE_PAGES.push('sftp.html');
}
