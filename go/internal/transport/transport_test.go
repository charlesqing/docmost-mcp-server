package transport

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	"github.com/charlesqing/docmost-mcp-server/go/internal/core"
)

func guardCfg(token string, hosts ...string) config.HTTPConfig {
	return config.HTTPConfig{Token: token, AllowedHosts: hosts, Path: "/mcp"}
}

func TestAuthorized(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)

	r.Header.Set("Authorization", "Bearer secret")
	if !authorized(r, guardCfg("secret")) {
		t.Error("valid token rejected")
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if authorized(r, guardCfg("secret")) {
		t.Error("wrong token accepted")
	}
	if authorized(r, guardCfg("secret")) {
		t.Error("missing token accepted")
	}
	r.Header.Set("Authorization", "bearer secret") // case-insensitive scheme
	if !authorized(r, guardCfg("secret")) {
		t.Error("lowercase scheme rejected")
	}
	r.Header.Set("Authorization", "Basic c2VjcmV0")
	if authorized(r, guardCfg("secret")) {
		t.Error("non-bearer scheme accepted")
	}
	// No token configured: open.
	if !authorized(httptest.NewRequest(http.MethodPost, "/mcp", nil), guardCfg("")) {
		t.Error("empty token should allow all")
	}
	// Prefix tokens must not match.
	r.Header.Set("Authorization", "Bearer secret-extra")
	if authorized(r, guardCfg("secret")) {
		t.Error("token prefix accepted")
	}
}

func TestHostAllowed(t *testing.T) {
	build := func(host string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Host = host
		return r
	}
	cfg := guardCfg("", "wiki.example.com", "localhost")

	if !hostAllowed(build("wiki.example.com"), cfg) {
		t.Error("exact host rejected")
	}
	if !hostAllowed(build("wiki.example.com:3001"), cfg) {
		t.Error("host with port rejected")
	}
	if !hostAllowed(build("WIKI.EXAMPLE.COM"), cfg) {
		t.Error("case-insensitive host rejected")
	}
	if !hostAllowed(build("localhost"), cfg) {
		t.Error("localhost rejected")
	}
	if hostAllowed(build("evil.example.com"), cfg) {
		t.Error("unlisted host allowed")
	}
	if hostAllowed(build("sub.wiki.example.com"), cfg) {
		t.Error("subdomain should not match bare entry")
	}
	// No allowlist: everything allowed.
	if !hostAllowed(build("anything.example.com"), guardCfg("")) {
		t.Error("empty allowlist should allow all hosts")
	}
}

func TestGuardWritesJSONRPCError(t *testing.T) {
	cfg := guardCfg("secret")
	handler := guard(http.NotFoundHandler(), cfg)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
	if rr.Header().Get("www-authenticate") == "" {
		t.Error("missing www-authenticate header")
	}
	if want := `{"jsonrpc":"2.0","error":{"code":-32001,"message":"Unauthorized"},"id":null}`; rr.Body.String() != want {
		t.Errorf("body = %q", rr.Body.String())
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Host = "evil.com"
	req.Header.Set("Authorization", "Bearer secret")
	guard(http.NotFoundHandler(), guardCfg("secret", "wiki.example.com")).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

// ---------- end-to-end parity tests ported from src/http.test.ts ----------

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func newTestClient(t *testing.T) *core.Client {
	t.Helper()
	cfg := config.Config{
		BaseURL:     "http://localhost:1", // tools/list never touches the API
		AuthToken:   "tok",
		SessionPath: filepath.Join(t.TempDir(), "session.json"),
		Safety:      config.DefaultSafetyConfig,
		HTTP:        config.DefaultHTTPConfig,
		Transport:   config.TransportStdio,
	}
	return core.NewClient(cfg)
}

func serveMCP(t *testing.T, httpCfg config.HTTPConfig) *httptest.Server {
	t.Helper()
	if httpCfg.Path == "" {
		httpCfg.Path = "/mcp"
	}
	s := NewMCPServer(config.Config{Toolsets: nil, HTTP: httpCfg}, newTestClient(t))
	opts := []server.StreamableHTTPOption{
		server.WithStateful(true),
		server.WithEndpointPath(httpCfg.Path),
		server.WithMaxRequestBodyBytes(4 * 1024 * 1024),
	}
	if httpCfg.SessionTTLms > 0 {
		opts = append(opts, server.WithSessionIdleTTL(time.Duration(httpCfg.SessionTTLms)*time.Millisecond))
	}
	handler := sessionGate(guard(server.NewStreamableHTTPServer(s, opts...), httpCfg), httpCfg)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r, httpCfg) {
			writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
			return
		}
		w.Header().Set("content-type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.Handle(httpCfg.Path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func postJSON(t *testing.T, url, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("content-type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func initialize(t *testing.T, url string) (sid string, status int) {
	t.Helper()
	resp := postJSON(t, url, initBody, nil)
	if resp.StatusCode/100 == 2 {
		sid = resp.Header.Get("Mcp-Session-Id")
	}
	return sid, resp.StatusCode
}

func TestSessionLifecycle(t *testing.T) {
	srv := serveMCP(t, guardCfg(""))
	sid, status := initialize(t, srv.URL+"/mcp")
	if status != 200 || sid == "" {
		t.Fatalf("initialize: status=%d sid=%q", status, sid)
	}
	// A tool listing on the established session works.
	resp := postJSON(t, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		map[string]string{"Mcp-Session-Id": sid})
	if resp.StatusCode != 200 {
		t.Errorf("tools/list status = %d", resp.StatusCode)
	}
	// DELETE ends the session; later requests on the id are refused.
	del, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mcp", nil)
	del.Header.Set("Mcp-Session-Id", sid)
	if dresp, err := http.DefaultClient.Do(del); err != nil || dresp.StatusCode != 200 {
		t.Fatalf("DELETE: %v %d", err, dresp.StatusCode)
	}
	resp = postJSON(t, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		map[string]string{"Mcp-Session-Id": sid})
	if resp.StatusCode != 404 {
		t.Errorf("post-delete status = %d, want 404", resp.StatusCode)
	}
}

func TestHTTPBearerRequired(t *testing.T) {
	srv := serveMCP(t, guardCfg("secret", "127.0.0.1", "localhost"))
	resp := postJSON(t, srv.URL+"/mcp", initBody, nil)
	if resp.StatusCode != 401 {
		t.Errorf("no token: status = %d, want 401", resp.StatusCode)
	}
	resp = postJSON(t, srv.URL+"/mcp", initBody, map[string]string{"Authorization": "Bearer wrong"})
	if resp.StatusCode != 401 {
		t.Errorf("wrong token: status = %d, want 401", resp.StatusCode)
	}
	resp = postJSON(t, srv.URL+"/mcp", initBody, map[string]string{"Authorization": "Bearer secret"})
	if resp.StatusCode != 200 {
		t.Errorf("valid token: status = %d, want 200", resp.StatusCode)
	}
}

func TestHealthzHonoursHostAllowlist(t *testing.T) {
	srv := serveMCP(t, guardCfg("", "localhost", "127.0.0.1"))
	// Default httptest host (127.0.0.1:port) is allowed.
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("allowed host healthz = %d err %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	// A forged Host outside the allowlist is refused even on healthz.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req.Host = "evil.example.com"
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("evil host healthz: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 403 {
		t.Errorf("evil host healthz = %d, want 403", resp2.StatusCode)
	}
}

func TestHealthzUnauthenticated(t *testing.T) {
	srv := serveMCP(t, guardCfg("secret"))
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok"`) {
		t.Errorf("healthz = %d %s", resp.StatusCode, body)
	}
}

func TestSessionCapAndOversizedBody(t *testing.T) {
	cfg := guardCfg("")
	cfg.MaxSessions = 1
	srv := serveMCP(t, cfg)
	sid, status := initialize(t, srv.URL+"/mcp")
	if status != 200 || sid == "" {
		t.Fatalf("first initialize: %d", status)
	}
	// Second initialize is refused with 503 while the first is live.
	resp := postJSON(t, srv.URL+"/mcp", initBody, nil)
	if resp.StatusCode != 503 {
		t.Errorf("over-cap initialize status = %d, want 503", resp.StatusCode)
	}
	// Deleting the session frees the slot.
	del, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mcp", nil)
	del.Header.Set("Mcp-Session-Id", sid)
	if dresp, err := http.DefaultClient.Do(del); err != nil || dresp.StatusCode != 200 {
		t.Fatalf("DELETE: %v", err)
	}
	if _, status := initialize(t, srv.URL+"/mcp"); status != 200 {
		t.Errorf("initialize after DELETE status = %d, want 200", status)
	}
	// Oversized bodies (>4 MiB) are rejected with 413.
	huge := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"` +
		strings.Repeat("x", 4*1024*1024+1) + `","version":"1"}}}`
	resp = postJSON(t, srv.URL+"/mcp", huge, nil)
	if resp.StatusCode != 413 {
		t.Errorf("oversized body status = %d, want 413", resp.StatusCode)
	}
	// Malformed JSON is rejected with 400.
	resp = postJSON(t, srv.URL+"/mcp", "{not json", nil)
	if resp.StatusCode != 400 {
		t.Errorf("invalid JSON status = %d, want 400", resp.StatusCode)
	}
}

func TestSessionIdleTTLExpires(t *testing.T) {
	cfg := guardCfg("")
	cfg.SessionTTLms = 150 // expire quickly
	srv := serveMCP(t, cfg)
	sid, status := initialize(t, srv.URL+"/mcp")
	if status != 200 || sid == "" {
		t.Fatalf("initialize: %d", status)
	}
	time.Sleep(1700 * time.Millisecond) // sweeper interval = max(TTL/2, 1s)
	resp := postJSON(t, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		map[string]string{"Mcp-Session-Id": sid})
	if resp.StatusCode != 404 {
		t.Errorf("expired session status = %d, want 404", resp.StatusCode)
	}
}
