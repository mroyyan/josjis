// The Staging tab of a website (/sites/{domain}/staging): copy a static, PHP or app site,
// push the copy back to live, undo the last push. Written by the generic staging feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file)) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · Staging</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-staging" id="staging" data-jj-page></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/staging.js"></script>');
  h = h.replace('\n<script src="/static/oneclick.js"></script>', ''); // the one-click apps belong to the Overview
  fs.writeFileSync(path.join(DST, 'staging.html'), h);
  globalThis.JJ_SITE_PAGES.push('staging.html');
}
