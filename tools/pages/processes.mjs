// The Processes tab of a website (/sites/{domain}/processes), and the scheduled
// malware scan card added under the Protection page. Written by the processes feature.
export default async function ({ fs, path, DST }) {
  const file = path.join(DST, 'site.html');
  if (!fs.existsSync(file)) return;
  let h = fs.readFileSync(file, 'utf8');
  h = h.replace('<title>Josjis · Website</title>', '<title>Josjis · Processes</title>');
  h = h.replace('<div class="jj-ov" id="overview"></div>', '<div class="jj-ov jj-procs" id="processes" data-jj-page></div>');
  h = h.replace('<script src="/static/wpinstall.js"></script>\n<script src="/static/siteops.js"></script>\n<script src="/static/site.js"></script>', '<script src="/static/processes.js"></script>');
  fs.writeFileSync(path.join(DST, 'processes.html'), h);
  globalThis.JJ_SITE_PAGES.push('processes.html');

  // The one-click apps dialog is offered on a site's Overview. It goes after
  // site.js, so other pages made from site.html still find its script block.
  let site = fs.readFileSync(file, 'utf8');
  if (!site.includes('/static/oneclick.js')) {
    site = site.replace('<script src="/static/site.js"></script>', '<script src="/static/site.js"></script>\n<script src="/static/oneclick.js"></script>');
    fs.writeFileSync(file, site);
  }

  const prot = path.join(DST, 'protect.html');
  if (fs.existsSync(prot)) {
    let p = fs.readFileSync(prot, 'utf8');
    if (!p.includes('/static/scansched.js')) {
      p = p.replace('<script src="/static/protect.js"></script>', '<script src="/static/protect.js"></script>\n<script src="/static/scansched.js"></script>');
      fs.writeFileSync(prot, p);
    }
  }
}
