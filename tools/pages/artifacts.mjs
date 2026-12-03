// The "Builds from CI" card on the Deployments page (artifact keys, waiting
// builds, activation). Written by the artifact deploy feature.
export default async function ({ fs, path, DST }) {
  const f = path.join(DST, 'deployments.html');
  if (!fs.existsSync(f)) return;
  let h = fs.readFileSync(f, 'utf8');
  const after = '<script src="/static/deployments.js"></script>';
  if (h.includes('/static/artifacts.js') || !h.includes(after)) return;
  h = h.replace(after, `${after}\n<script src="/static/artifacts.js"></script>`);
  fs.writeFileSync(f, h);
}
