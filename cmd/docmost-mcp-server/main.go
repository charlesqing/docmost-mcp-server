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
	pool := core.NewPool(cfg)
	// Best-effort startup probe per account: validates backend reachability
	// and credentials early. Probes run in the background so the transport
	// starts listening immediately — a slow or unresponsive Docmost
	// /api/version endpoint must not delay every restart by the probe
	// budget. Results are cached per client (ProbeVersion is lazy +
	// mutex-guarded). Failure only warns; DOCMOST_PROBE_OFF skips probing.
	if cfg.ProbesOff {
		fmt.Fprintln(os.Stderr, "[docmost-mcp-server] startup probe disabled (DOCMOST_PROBE_OFF=true)")
	} else {
		// Budget = the configured API timeout (default 30s), not a short
		// fixed value: self-hosted Docmost's /api/version endpoint can take
		// ~5s to answer even with a valid token, so a 5s budget failed on
		// every boot. The probe runs in the background, so a large budget
		// costs nothing — the transport listens immediately regardless.
		for _, nc := range pool.All() {
			go func(name string, client *core.Client) {
				pctx, pcancel := context.WithTimeout(context.Background(),
					time.Duration(core.APITimeoutMs())*time.Millisecond)
				defer pcancel()
				probe := client.ProbeVersion(pctx)
				if probe.Error != "" {
					fmt.Fprintf(os.Stderr, "[docmost-mcp-server] startup probe failed for account %q (continuing anyway): %s\n", name, probe.Error)
				} else {
					fmt.Fprintf(os.Stderr, "[docmost-mcp-server] startup probe ok for account %q: Docmost reachable, version %s\n", name, probe.Version)
				}
			}(nc.Name, nc.Client)
		}
	}
	if cfg.Transport == "http" {
		return transport.RunHTTP(cfg, pool)
	}
	return transport.RunStdio(cfg, pool)
}
