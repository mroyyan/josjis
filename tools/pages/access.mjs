// The Access tab of a website (/sites/{domain}/access). Written by the access feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file) || !fs.existsSync('tools/src/access.js')) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · Access</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-access" id="access" data-jj-page></div>' + (fs.existsSync('tools/src/filter.js') ? '\n<div class="jj-ov jj-filter" id="filter" data-jj-page></div>' : ''));
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/access.js"></script>' + (fs.existsSync('tools/src/filter.js') ? '\n<script src="/static/filter.js"></script>' : ''));
  fs.writeFileSync(path.join(DST, 'access.html'), h);
}
