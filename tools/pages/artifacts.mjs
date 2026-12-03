// The "Builds from CI", "Previews" and "Release mode" cards on the Deployments
// page (artifact keys, waiting builds, activation, per-branch previews, and
// release mode of a PHP site). Written by the artifact deploy, preview and PHP
// release features.
export default async function ({ fs, path, DST }) {
  const f = path.join(DST, 'deployments.html');
  if (!fs.existsSync(f)) return;
  let h = fs.readFileSync(f, 'utf8');
  const after = '<script src="/static/deployments.js"></script>';
  if (!h.includes(after) || h.includes('/static/artifacts.js')) return;
  h = h.replace(after, `${after}\n<script src="/static/artifacts.js"></script>\n<script src="/static/previews.js"></script>\n<script src="/static/releases.js"></script>`);
  fs.writeFileSync(f, h);
}
