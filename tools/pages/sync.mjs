// Two cards added to existing pages: a website's copy on another server (under
// its Overview) and PostgreSQL replication with assisted failover (under the
// Databases list). Written by the site sync and failover feature.
export default async function ({ fs, path, DST }) {
  const add = (file, after, script) => {
    const f = path.join(DST, file);
    if (!fs.existsSync(f)) return;
    let h = fs.readFileSync(f, 'utf8');
    if (h.includes(`/static/${script}`)) return;
    h = h.replace(after, `${after}\n<script src="/static/${script}"></script>`);
    fs.writeFileSync(f, h);
  };
  add('site.html', '<script src="/static/site.js"></script>', 'sitesync.js');
  add('databases.html', '<script src="/static/databases.js"></script>', 'replication.js');
}
