package web

import (
	"io/fs"
	"net/http"
	"strings"
)

// staticFiles serves the panel's own scripts, styles and fonts. It answers files only: a folder
// (a path ending in "/", or one that names a directory) is a 404, so the file names of the
// program are not listed to visitors who are not signed in.
func (s *Server) staticFiles() http.Handler {
	files := http.StripPrefix("/static/", http.FileServerFS(s.static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/static" || strings.HasSuffix(p, "/") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(p, "/static/")
		if fi, err := fs.Stat(s.static, name); err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
}
