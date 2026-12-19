// docmost-mcp-server is the Go port of the Docmost MCP server (v0.1.2).
// Single static binary; stdio by default, DOCMOST_TRANSPORT=http for Streamable HTTP.
package main

import (
	"fmt"
	"os"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	"github.com/charlesqing/docmost-mcp-server/go/internal/core"
	"github.com/charlesqing/docmost-mcp-server/go/internal/transport"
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
	cfg := config.Load()
	client := core.NewClient(cfg)
	if cfg.Transport == "http" {
		return transport.RunHTTP(cfg, client)
	}
	return transport.RunStdio(cfg, client)
}
