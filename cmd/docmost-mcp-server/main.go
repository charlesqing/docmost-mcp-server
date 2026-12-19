// docmost-mcp-server is the Go implementation of the Docmost MCP server.
// Single static binary; stdio by default, DOCMOST_TRANSPORT=http for Streamable HTTP.
package main

import (
	"fmt"
	"os"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	"github.com/charlesqing/docmost-mcp-server/internal/core"
	"github.com/charlesqing/docmost-mcp-server/internal/transport"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	// Config validation happens before any server starts; surface it like TS does.
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
				return
			}
			err = fmt.Errorf("%v", r)
		}
	}()
	// Load .env (working directory) before resolving config; process
	// environment variables take precedence over file values.
	if path := config.ApplyDotEnv(); path != "" {
		fmt.Fprintf(os.Stderr, "[docmost-mcp-server] loaded environment from %s\n", path)
	}
	cfg := config.Load()
	client := core.NewClient(cfg)
	if cfg.Transport == "http" {
		return transport.RunHTTP(cfg, client)
	}
	return transport.RunStdio(cfg, client)
}
