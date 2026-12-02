# Pages of features

A file `tools/pages/<feature>.mjs` exports `export default async function ({ fs, path, DST })`
and writes the HTML of its page(s) into `DST` (internal/web/static). Pages of a website
(`/sites/{domain}/<page>`) start from `site.html`, as `tools/livepages.mjs` does for the
Tasks page; add the file name to `globalThis.JJ_SITE_PAGES` so the website frame is added.

Style sheets of a feature go in `tools/css/<feature>.css`; they are appended to `app.css`.
Scripts go in `tools/src/<feature>.js` (they must not use inline script or style: the CSP forbids both).
