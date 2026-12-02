// The Activity tab of a website (/sites/{domain}/activity). Written by the activity feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file) || !fs.existsSync('tools/src/activity.js')) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · Activity</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-activity" id="activity" data-jj-page></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/activity.js"></script>');
  fs.writeFileSync(path.join(DST, 'activity.html'), h);
}
