// The Performance tab of a website (/sites/{domain}/performance). Written by the performance feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file) || !fs.existsSync('tools/src/performance.js')) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · Performance</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-performance" id="performance" data-jj-page></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/performance.js"></script>');
  fs.writeFileSync(path.join(DST, 'performance.html'), h);
}
