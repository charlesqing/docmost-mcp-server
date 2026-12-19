// Package transport wires stdio and Streamable HTTP MCP endpoints.
// Port of src/server.ts + src/http.ts (v0.1.2).
package transport

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	"github.com/charlesqing/docmost-mcp-server/go/internal/core"
	"github.com/charlesqing/docmost-mcp-server/go/internal/tools"
	"github.com/charlesqing/docmost-mcp-server/go/internal/version"
)

var loopbackHosts = map[string]bool{
	"127.0.0.1": true, "localhost": true, "::1": true, "[::1]": true,
}

// NewMCPServer builds an MCP server (tools, prompts, resources) for a config.
func NewMCPServer(cfg config.Config, client *core.Client) *server.MCPServer {
	s := server.NewMCPServer("docmost-mcp-server", packageVersion(),
		server.WithLogging(),
		server.WithRecovery(),
	)
	tools.RegisterAll(s, client, cfg.Toolsets)
	tools.RegisterPromptsAndResources(s)
	return s
}

func packageVersion() string {
	return version.PackageVersion
}

// RunStdio serves MCP over stdin/stdout until the connection closes.
func RunStdio(cfg config.Config, client *core.Client) error {
	s := NewMCPServer(cfg, client)
	return server.ServeStdio(s)
}

// RunHTTP serves MCP over Streamable HTTP with Bearer auth, host allowlist,
// 4 MiB body cap, idle-session TTL and an unauthenticated healthz probe.
func RunHTTP(cfg config.Config, client *core.Client) error {
	httpCfg := cfg.HTTP
	s := NewMCPServer(cfg, client)
	opts := []server.StreamableHTTPOption{
		server.WithStateful(true),
		server.WithMaxRequestBodyBytes(4 * 1024 * 1024),
		server.WithEndpointPath(httpCfg.Path),
	}
	if httpCfg.SessionTTLms > 0 {
		opts = append(opts, server.WithSessionIdleTTL(
			time.Duration(httpCfg.SessionTTLms)*time.Millisecond))
	}
	if httpCfg.AllowedHosts != nil && len(httpCfg.AllowedHosts) > 0 {
		opts = append(opts, server.WithAllowedHosts(httpCfg.AllowedHosts...))
	}
	mcpHandler := server.NewStreamableHTTPServer(s, opts...)

	mux := http.NewServeMux()
	// Liveness probe is deliberately unauthenticated so load balancers can use it.
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.Handle(httpCfg.Path, guard(mcpHandler, httpCfg))

	addr := net.JoinHostPort(httpCfg.Host, fmt.Sprintf("%d", httpCfg.Port))
	log.Printf("[docmost-mcp] Streamable HTTP listening on http://%s:%d%s", httpCfg.Host, httpCfg.Port, httpCfg.Path)
	if httpCfg.Token == "" && !loopbackHosts[httpCfg.Host] {
		log.Printf("[docmost-mcp] WARNING: listening on a non-loopback interface without DOCMOST_HTTP_TOKEN; anyone who can reach this port can use your Docmost credentials.")
	}
	srv := &http.Server{Addr: addr, Handler: mux}
	return srv.ListenAndServe()
}

var bearerRe = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)

// guard adds constant-time Bearer auth and a Host allowlist in front of MCP.
func guard(next http.Handler, httpCfg config.HTTPConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r, httpCfg) {
			writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
			return
		}
		if !authorized(r, httpCfg) {
			w.Header().Set("content-type", "application/json")
			w.Header().Set("www-authenticate", `Bearer realm="docmost-mcp-server"`)
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"Unauthorized"},"id":null}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSONRPCError(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"jsonrpc":"2.0","error":{"code":%d,"message":%q},"id":null}`, code, message)
}

// authorized performs a constant-time token comparison; an absent or
// malformed header is always rejected.
func authorized(r *http.Request, httpCfg config.HTTPConfig) bool {
	if httpCfg.Token == "" {
		return true
	}
	m := bearerRe.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return false
	}
	provided := []byte(m[1])
	expected := []byte(httpCfg.Token)
	return len(provided) == len(expected) &&
		subtle.ConstantTimeCompare(provided, expected) == 1
}

func hostAllowed(r *http.Request, httpCfg config.HTTPConfig) bool {
	if len(httpCfg.AllowedHosts) == 0 {
		return true
	}
	host := strings.ToLower(r.Host)
	hostname := host
	// Strip the port like net.SplitHostPort, tolerating bare hosts and IPv6.
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	} else if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end > 0 {
			hostname = host[1:end]
		}
	}
	for _, allowed := range httpCfg.AllowedHosts {
		if strings.EqualFold(host, allowed) || strings.EqualFold(hostname, allowed) {
			return true
		}
	}
	return false
}
