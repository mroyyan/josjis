package actions

import (
	"fmt"
	"regexp"
	"strings"
)

// Python apps. A Python site is an app like a Go or Node.js one: deployed from
// Git into releases, run by a sandboxed service as the site's own user, and
// reached through the web server on a loopback port. The service runs the
// distribution's Gunicorn (a WSGI server) on the module and callable the site
// names, for example app.wsgi:application. Dependencies are the distribution's
// Python packages only: Josjis does not create a virtualenv or run pip, because
// that would download and run code from PyPI as part of a deploy.

const pythonBin = "/usr/bin/python3"

// pythonEntryRe is module:callable. Both parts become one word of a unit
// file's command line, so only identifier characters and dots are allowed.
var pythonEntryRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]{0,60}:[A-Za-z_][A-Za-z0-9_]{0,60}$`)

// pythonExec is the app service's command line, built from validated parts.
func pythonExec(s Site) string {
	return fmt.Sprintf("%s -m gunicorn --bind 127.0.0.1:%d --workers 2 --timeout 60 %s", pythonBin, s.Port, s.Entry)
}

// pythonModuleFiles are the files a release must have for its entry module:
// app.wsgi is app/wsgi.py or the package app/wsgi/__init__.py.
func pythonModuleFiles(entry string) []string {
	mod := strings.ReplaceAll(strings.SplitN(entry, ":", 2)[0], ".", "/")
	return []string{mod + ".py", mod + "/__init__.py"}
}

func init() {
	catalog = append(catalog, Component{ID: "python", Name: "Python", Desc: "Runs Python web apps (WSGI) with Gunicorn as services", Kind: KindRuntime, RAMMB: 0, Packages: []string{"python3", "gunicorn"}})
}
