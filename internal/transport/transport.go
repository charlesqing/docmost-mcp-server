// Package transport wires stdio and Streamable HTTP MCP endpoints.
// Port of src/server.ts + src/http.ts (v0.1.2).
package transport

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	"github.com/charlesqing/docmost-mcp-server/internal/core"
	"github.com/charlesqing/docmost-mcp-server/internal/metrics"
	"github.com/charlesqing/docmost-mcp-server/internal/tools"
	"github.com/charlesqing/docmost-mcp-server/internal/version"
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
func RunStdio(cfg config.Config, pool *core.Pool) error {
	s := NewMCPServer(cfg, pool.Default())
	return server.ServeStdio(s)
}

func newHTTPMux(httpCfg config.HTTPConfig, mcpHandler http.Handler, gate *sessionGateState, pool *core.Pool) http.Handler {
	mux := http.NewServeMux()
	// Liveness probe skips auth (for load balancers) but honours the Host
	// allowlist, like the TS server.
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r, httpCfg) {
			writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
			return
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"status":"ok","sessions":%d}`, gate.count())
	})
	// Auth runs before the session gate: an unauthenticated request must not
	// be able to free gate slots via DELETE or probe the 503 state.
	mux.Handle(httpCfg.Path, guard(gate.middleware(mcpHandler), httpCfg, pool))
	// /metrics: Prometheus text exposition, off by default via
	// DOCMOST_HTTP_METRICS_OFF=true. Host allowlist applies like /healthz;
	// the payload exposes tool names and traffic stats only, never tokens.
	if !httpCfg.MetricsOff {
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
			if !hostAllowed(r, httpCfg) {
				writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
				return
			}
			w.Header().Set("Content-Type", metrics.ContentType)
			_, _ = io.WriteString(w, metrics.Default.Render())
		})
	}

	// Request metrics for every route; unknown paths collapse to "/other" so
	// scanner noise cannot grow the metrics maps without limit.
	knownRoutes := map[string]bool{httpCfg.Path: true, "/healthz": true, "/metrics": true}
	routeOf := func(r *http.Request) string {
		if knownRoutes[r.URL.Path] {
			return r.URL.Path
		}
		return "/other"
	}
	return metrics.Default.RouteMiddleware(routeOf, mux)
}

// RunHTTP serves MCP over Streamable HTTP with Bearer auth, host allowlist,
// 4 MiB body cap, idle-session TTL and an unauthenticated healthz probe.
// Each request's gateway Bearer token selects the Docmost account client
// (DOCMOST_ACCOUNTS); that client travels in the request context and every
// tool resolves it at call time.
func RunHTTP(cfg config.Config, pool *core.Pool) error {
	httpCfg := cfg.HTTP
	s := NewMCPServer(cfg, pool.Default())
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
	// DOCMOST_HTTP_JSON_RESPONSE=true replies with plain JSON instead of SSE.
	if httpCfg.JSONResponse {
		opts = append(opts, server.WithDisableStreaming(true))
	}
	mcpHandler := server.NewStreamableHTTPServer(s, opts...)
	gate := newSessionGate(httpCfg)
	handler := newHTTPMux(httpCfg, mcpHandler, gate, pool)

	addr := net.JoinHostPort(httpCfg.Host, fmt.Sprintf("%d", httpCfg.Port))
	log.Printf("[docmost-mcp-server] Streamable HTTP listening on http://%s:%d%s", httpCfg.Host, httpCfg.Port, httpCfg.Path)
	if httpCfg.Token == "" && !loopbackHosts[httpCfg.Host] {
		log.Printf("[docmost-mcp-server] WARNING: listening on a non-loopback interface without DOCMOST_HTTP_TOKEN; anyone who can reach this port can use your Docmost credentials.")
	}
	srv := &http.Server{Addr: addr, Handler: handler}
	return srv.ListenAndServe()
}

var bearerRe = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)

// maxMCPBodyBytes mirrors the 4 MiB cap handed to the streamable transport.
const maxMCPBodyBytes = 4 * 1024 * 1024

// sessionGateState caps the number of concurrently active MCP sessions,
// mirroring the TS server's DOCMOST_HTTP_MAX_SESSIONS behaviour (503 once
// full). A slot is reserved when an initialize arrives and only confirmed
// once the handshake answers 2xx, so concurrent initializes cannot overrun
// the cap.
type sessionGateState struct {
	mu      sync.Mutex
	active  map[string]bool
	pending int
	max     int
}

func newSessionGate(httpCfg config.HTTPConfig) *sessionGateState {
	g := &sessionGateState{active: map[string]bool{}, max: httpCfg.MaxSessions}
	if g.max <= 0 {
		g.max = 0 // cap disabled
	}
	return g
}

func (g *sessionGateState) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.active)
}

// middleware wraps the MCP handler with the gate. When the cap is disabled it
// returns next unchanged.
func (g *sessionGateState) middleware(next http.Handler) http.Handler {
	if g.max <= 0 {
		return next // cap disabled
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sid := r.Header.Get("Mcp-Session-Id")
		if sid != "" && strings.EqualFold(r.Method, http.MethodDelete) {
			g.mu.Lock()
			delete(g.active, sid)
			g.mu.Unlock()
			next.ServeHTTP(w, r)
			return
		}
		if sid == "" && r.Method == http.MethodPost {
			// Peek the body: only true initialize requests consume a session
			// slot; oversized or malformed bodies pass through so the streamable
			// transport answers with 413/400 itself.
			isInit := false
			if raw, err := io.ReadAll(io.LimitReader(r.Body, maxMCPBodyBytes+1)); err == nil {
				r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(raw))
				var probe struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(raw, &probe) == nil {
					isInit = probe.Method == "initialize"
				}
			}
			if isInit {
				g.mu.Lock()
				full := len(g.active)+g.pending >= g.max
				if !full {
					g.pending++
				}
				g.mu.Unlock()
				if full {
					w.Header().Set("content-type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Too many active sessions; delete a session or wait for the idle TTL"},"id":null}`)
					return
				}
				rec := &capRecorder{ResponseWriter: w}
				next.ServeHTTP(rec, r)
				g.mu.Lock()
				g.pending--
				if newID := rec.Header().Get("Mcp-Session-Id"); newID != "" && rec.code/100 == 2 {
					g.active[newID] = true
				}
				g.mu.Unlock()
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// capRecorder captures the status code so a failed initialize never counts.
type capRecorder struct {
	http.ResponseWriter
	code int
}

func (r *capRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *capRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// guard adds constant-time Bearer auth and a Host allowlist in front of MCP.
// A valid token also selects the account client for this request, stored in
// the request context for tool handlers.
func guard(next http.Handler, httpCfg config.HTTPConfig, pool *core.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r, httpCfg) {
			writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
			return
		}
		client, ok := authenticate(r, httpCfg, pool)
		if !ok {
			w.Header().Set("content-type", "application/json")
			w.Header().Set("www-authenticate", `Bearer realm="docmost-mcp-server"`)
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"Unauthorized"},"id":null}`)
			return
		}
		next.ServeHTTP(w, r.WithContext(core.WithClient(r.Context(), client)))
	})
}

func writeJSONRPCError(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"jsonrpc":"2.0","error":{"code":%d,"message":%q},"id":null}`, code, message)
}

// authenticate performs a constant-time token comparison against the default
// token and every configured account token; an absent or malformed header is
// always rejected. It returns the client whose credentials this request runs
// under. With no tokens configured (loopback dev mode) everything maps to
// the default client.
func authenticate(r *http.Request, httpCfg config.HTTPConfig, pool *core.Pool) (*core.Client, bool) {
	m := bearerRe.FindStringSubmatch(r.Header.Get("Authorization"))
	provided := ""
	if m != nil {
		provided = m[1]
	}
	if httpCfg.Token != "" &&
		len(provided) == len(httpCfg.Token) &&
		subtle.ConstantTimeCompare([]byte(provided), []byte(httpCfg.Token)) == 1 {
		return pool.Default(), true
	}
	if client, ok := pool.ByToken(provided); ok {
		return client, true
	}
	// Open mode: no default token and no accounts configured.
	if httpCfg.Token == "" && pool.Count() == 0 {
		return pool.Default(), true
	}
	return nil, false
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
