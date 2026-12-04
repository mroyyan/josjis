package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"josjis/internal/mcp"
	"josjis/internal/panelclient"
	"josjis/internal/version"
)

// mcp runs the MCP server on standard input and output. It needs an API token:
// there is nobody to ask for a password or an authenticator code, and a token
// can never run anything that needs one.
func (e *Env) mcp(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	var o opts
	o.register(fs)
	allow := fs.Bool("allow-write", false, "also offer tools that change the server (restart a service)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tok, err := e.token(&o)
	if err != nil {
		return err
	}
	if tok == "" {
		return errors.New("the MCP server needs an API token: set JOSJIS_TOKEN (Settings > API tokens; read scopes are enough, add services:write only with --allow-write)")
	}
	base := o.url
	if base == "" {
		base = e.Getenv("JOSJIS_URL")
	}
	if base == "" {
		base = DefaultPanelURL()
	}
	c, err := panelclient.New(base, tok, o.insecure)
	if err != nil {
		return err
	}
	fmt.Fprintln(e.Stderr, "josjis MCP server ready (token auth, write tools:", map[bool]string{true: "on", false: "off"}[*allow]+")")
	return mcp.Serve(ctx, e.Stdin, e.Stdout, c, mcp.Options{Version: version.Current(), AllowWrite: *allow})
}
