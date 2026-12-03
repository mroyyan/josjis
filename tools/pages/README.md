# Pages of features

A file `tools/pages/<feature>.mjs` exports `export default async function ({ fs, path, DST })`
and writes the HTML of its page(s) into `DST` (internal/web/static). Pages of a website
(`/sites/{domain}/<page>`) start from `site.html`, as `tools/livepages.mjs` does for the
Tasks page; add the file name to `globalThis.JJ_SITE_PAGES` so the website frame is added.

Style sheets of a feature go in `tools/css/<feature>.css`; they are appended to `app.css`.
Scripts go in `tools/src/<feature>.js` (they must not use inline script or style: the CSP forbids both).

## Colours and the light theme

Write colours as plain literals of the dark design (`color: #8C8C94`). The build
(`tools/theme.mjs`, called from `livepages.mjs`) turns every colour of the final CSS
into a custom property with a dark and a light value, and stops with a list when a
colour has no light value yet: add it to `LIGHT` in `tools/theme.mjs` (text needs
4.5:1 on white and on the page colour, `node --test tools/theme.test.mjs` checks).
Text on lime, `#111` or the coloured tiles keeps its colour. Anything the mapping
cannot know goes in `tools/css/theme.css` as a `:root[data-theme="light"]` rule.
The choice itself (Dark, Light, Follow the system) is made on Settings → Account and
kept per browser by `tools/src/theme.js`, which every page loads in `<head>`.

