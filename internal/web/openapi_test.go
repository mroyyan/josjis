package web

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// buildOpenAPI turns the route table in server.go into an OpenAPI 3.1 document.
func buildOpenAPI(t *testing.T) []byte {
	t.Helper()
	b, err := webSources()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/v1[^"]*)", s\.(authed|api|public|artifactKey)\((?:store\.Role(\w+))?(?:, "([a-z:]+)")?`)
	paths := map[string]map[string]any{}
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		method, path, wrap, role, scope := m[1], m[2], m[3], strings.ToLower(m[4]), m[5]
		op := map[string]any{
			"operationId": strings.ToLower(method) + strings.NewReplacer("/api/v1", "", "/", "_", "{", "", "}", "", ".", "_", "-", "_").Replace(path),
			"responses":   map[string]any{"200": map[string]string{"description": "Success."}, "401": map[string]string{"description": "Not signed in."}, "403": map[string]string{"description": "The role or token scope is not enough, or a fresh second factor is needed (code reauth_required)."}},
		}
		var params []map[string]any
		for _, p := range regexp.MustCompile(`\{([^}]+)\}`).FindAllStringSubmatch(path, -1) {
			params = append(params, map[string]any{"name": p[1], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
		}
		if params != nil {
			op["parameters"] = params
		}
		switch wrap {
		case "public":
			op["security"] = []any{}
		case "api":
			op["security"] = []any{map[string]any{"session": []string{}}, map[string]any{"token": []string{scope}}}
			op["x-token-scope"] = scope
		case "artifactKey":
			op["security"] = []any{map[string]any{"artifactKey": []string{}}}
			op["x-artifact-key"] = true
		default:
			op["security"] = []any{map[string]any{"session": []string{}}}
		}
		if role != "" {
			op["x-minimum-role"] = role
		}
		pathKey := path
		if paths[pathKey] == nil {
			paths[pathKey] = map[string]any{}
		}
		paths[pathKey][strings.ToLower(method)] = op
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "JosJis panel API",
			"description": "Routes, methods, minimum roles and token scopes. Request and response bodies are described in docs/api.md. Actions that need a fresh second factor answer 403 with code reauth_required.",
			"version":     "1",
			"license":     map[string]string{"name": "AGPL-3.0-or-later"},
		},
		"servers": []any{map[string]string{"url": "/"}},
		"paths":   paths,
		"components": map[string]any{"securitySchemes": map[string]any{
			"session":     map[string]any{"type": "apiKey", "in": "cookie", "name": "session"},
			"token":       map[string]any{"type": "http", "scheme": "bearer", "description": "An API token (jj_...). Never more than an operator; cannot run actions that need a second factor."},
			"artifactKey": map[string]any{"type": "http", "scheme": "bearer", "description": "An artifact key (jja_...) for one site. Good for the upload route that carries it and no other route; it cannot activate a build, read or list anything. Where an administrator turned on auto-activation for the site (off by default), a build uploaded with it for the configured branch goes live without a person, so on such a site the key lives at most 30 days, can be pinned to one branch when it is made (branch) and can be limited to source addresses (allowed_sources)."},
		}},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

func TestOpenAPIIsCurrent(t *testing.T) {
	want := buildOpenAPI(t)
	if os.Getenv("UPDATE_OPENAPI") != "" {
		if err := os.WriteFile("openapi.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("openapi.json is out of date with the route table in server.go: run  UPDATE_OPENAPI=1 go test ./internal/web -run TestOpenAPIIsCurrent")
	}
	var doc struct{ Paths map[string]map[string]any }
	if err := json.Unmarshal(got, &doc); err != nil || len(doc.Paths) < 50 {
		t.Fatalf("the document is not usable: %v (%d paths)", err, len(doc.Paths))
	}
}
