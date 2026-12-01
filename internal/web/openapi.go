package web

import (
	_ "embed"
	"net/http"
)

// openAPI describes every API route: its path, method, the role it needs and
// the token scope that reaches it. It is generated from the route table by
// TestOpenAPIIsCurrent, so it cannot fall out of date unnoticed.
//
//go:embed openapi.json
var openAPI []byte

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(openAPI)
}
