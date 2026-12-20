// docmost-mcp-server is the Go implementation of the Docmost MCP server.
// Single static binary; stdio by default, DOCMOST_TRANSPORT=http for Streamable HTTP.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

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
	// Best-effort startup probe: validates backend reachability and
	// credentials early. The result is cached in the client (ProbeVersion is
	// lazy), so this also primes the session. Failure only warns — the server
	// can boot before Docmost is reachable.
	pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
	probe := client.ProbeVersion(pctx)
	pcancel()
	if probe.Error != "" {
		fmt.Fprintf(os.Stderr, "[docmost-mcp-server] startup probe failed (continuing anyway): %s\n", probe.Error)
	} else {
		fmt.Fprintf(os.Stderr, "[docmost-mcp-server] startup probe ok: Docmost reachable, version %s\n", probe.Version)
	}
	if cfg.Transport == "http" {
		return transport.RunHTTP(cfg, client)
	}
	return transport.RunStdio(cfg, client)
}
