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

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	"github.com/charlesqing/docmost-mcp-server/internal/core"
)

func guardCfg(token string, hosts ...string) config.HTTPConfig {
	return config.HTTPConfig{Token: token, AllowedHosts: hosts, Path: "/mcp"}
}

// testPool is an account-less pool: the default client serves every token.
func testPool() *core.Pool { return core.NewPool(config.Config{}) }

// authOK reports whether authenticate accepts the request.
func authOK(r *http.Request, httpCfg config.HTTPConfig) bool {
	_, ok := authenticate(r, httpCfg, testPool())
	return ok
}

func TestAuthorized(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)

	r.Header.Set("Authorization", "Bearer secret")
	if !authOK(r, guardCfg("secret")) {
		t.Error("valid token rejected")
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if authOK(r, guardCfg("secret")) {
		t.Error("wrong token accepted")
	}
	if authOK(httptest.NewRequest(http.MethodPost, "/mcp", nil), guardCfg("secret")) {
		t.Error("missing token accepted")
	}
	r.Header.Set("Authorization", "bearer secret") // case-insensitive scheme
	if !authOK(r, guardCfg("secret")) {
		t.Error("lowercase scheme rejected")
	}
	r.Header.Set("Authorization", "Basic c2VjcmV0")
	if authOK(r, guardCfg("secret")) {
		t.Error("non-bearer scheme accepted")
	}
	// No token configured: open.
	if !authOK(httptest.NewRequest(http.MethodPost, "/mcp", nil), guardCfg("")) {
		t.Error("empty token should allow all")
	}
	// Prefix tokens must not match.
	r.Header.Set("Authorization", "Bearer secret-extra")
	if authOK(r, guardCfg("secret")) {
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
	handler := guard(http.NotFoundHandler(), cfg, testPool())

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
	guard(http.NotFoundHandler(), guardCfg("secret", "wiki.example.com"), testPool()).ServeHTTP(rr, req)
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
	gate := newSessionGate(httpCfg)
	handler := guard(gate.middleware(server.NewStreamableHTTPServer(s, opts...)), httpCfg, testPool())
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r, httpCfg) {
			writeJSONRPCError(w, http.StatusForbidden, -32000, "Forbidden Host header")
			return
		}
		w.Header().Set("content-type", "application/json")
		fmt.Fprintf(w, `{"status":"ok","sessions":%d}`, gate.count())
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

func initialize(t *testing.T, url string, headers ...map[string]string) (sid string, status int) {
	t.Helper()
	var hdr map[string]string
	if len(headers) > 0 {
		hdr = headers[0]
	}
	resp := postJSON(t, url, initBody, hdr)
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

// Auth must run before the session gate: an unauthenticated DELETE cannot
// free gate slots, and an unauthenticated initialize cannot probe the 503.
func TestGateBehindAuth(t *testing.T) {
	cfg := guardCfg("secret")
	cfg.MaxSessions = 1
	srv := serveMCP(t, cfg)
	sid, status := initialize(t, srv.URL+"/mcp", map[string]string{"Authorization": "Bearer secret"})
	if status != 200 || sid == "" {
		t.Fatalf("first initialize: %d", status)
	}
	// Unauthenticated initialize hits 401 (auth first), not the 503 gate.
	resp := postJSON(t, srv.URL+"/mcp", initBody, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthenticated initialize status = %d, want 401", resp.StatusCode)
	}
	// Unauthenticated DELETE must not free the occupied slot.
	del, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mcp", nil)
	del.Header.Set("Mcp-Session-Id", sid)
	if dresp, err := http.DefaultClient.Do(del); err != nil || dresp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated DELETE: %v, status %d", err, dresp.StatusCode)
	}
	if _, status := initialize(t, srv.URL+"/mcp", map[string]string{"Authorization": "Bearer secret"}); status != 503 {
		t.Errorf("initialize after unauthenticated DELETE status = %d, want 503 (slot still held)", status)
	}
	// Authenticated DELETE frees the slot.
	del2, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mcp", nil)
	del2.Header.Set("Mcp-Session-Id", sid)
	del2.Header.Set("Authorization", "Bearer secret")
	if dresp, err := http.DefaultClient.Do(del2); err != nil || dresp.StatusCode != 200 {
		t.Fatalf("authenticated DELETE: %v", err)
	}
	if _, status := initialize(t, srv.URL+"/mcp", map[string]string{"Authorization": "Bearer secret"}); status != 200 {
		t.Errorf("initialize after authenticated DELETE status = %d, want 200", status)
	}
}

// Concurrent initializes cannot overrun the cap: a slot is reserved when the
// initialize arrives, not when its handshake completes.
func TestSessionCapConcurrentInitialize(t *testing.T) {
	cfg := guardCfg("")
	cfg.MaxSessions = 2
	srv := serveMCP(t, cfg)
	const burst = 6
	type result struct {
		status int
		sid    string
	}
	results := make(chan result, burst)
	for i := 0; i < burst; i++ {
		go func() {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(initBody))
			req.Header.Set("content-type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- result{status: -1}
				return
			}
			defer resp.Body.Close()
			results <- result{status: resp.StatusCode, sid: resp.Header.Get("Mcp-Session-Id")}
		}()
	}
	ok, refused := 0, 0
	for i := 0; i < burst; i++ {
		r := <-results
		if r.status == 200 {
			ok++
			if r.sid == "" {
				t.Fatal("200 initialize without a session id")
			}
		} else if r.status == 503 {
			refused++
		} else {
			t.Fatalf("unexpected status %d", r.status)
		}
	}
	if ok != 2 || refused != 4 {
		t.Errorf("concurrent initialize ok=%d refused=%d, want 2/4", ok, refused)
	}
}

func TestHealthzReportsSessionCount(t *testing.T) {
	cfg := guardCfg("")
	cfg.MaxSessions = 1
	srv := serveMCP(t, cfg)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"sessions":0`) {
		t.Errorf("empty healthz body = %s, want sessions:0", body)
	}
	if sid, status := initialize(t, srv.URL+"/mcp"); status != 200 || sid == "" {
		t.Fatalf("initialize: %d", status)
	}
	resp2, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(string(body2), `"sessions":1`) {
		t.Errorf("healthz after initialize = %s, want sessions:1", body2)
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

// ---------- multi-account: gateway token → account client ----------

func multiAccountPool(t *testing.T) (*core.Pool, *core.Client, *core.Client) {
	t.Helper()
	base := config.Config{
		BaseURL:     "http://localhost:1",
		AuthToken:   "tok",
		SessionPath: filepath.Join(t.TempDir(), "session.json"),
		Safety:      config.DefaultSafetyConfig,
		HTTP:        config.DefaultHTTPConfig,
		Transport:   config.TransportStdio,
		Accounts: []config.Account{
			{Name: "alice", Token: "tok-a", Email: "a@x.com", Password: "pa"},
			{Name: "bob", Token: "tok-b", AuthToken: "jwt-b"},
		},
	}
	p := core.NewPool(base)
	all := p.All()
	return p, all[1].Client, all[2].Client
}

func TestAuthenticateSelectsAccountClient(t *testing.T) {
	p, alice, bob := multiAccountPool(t)
	cfg := guardCfg("main")

	mkReq := func(tok string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		return r
	}

	if c, ok := authenticate(mkReq("main"), cfg, p); !ok || c != p.Default() {
		t.Error("main token did not select the default client")
	}
	if c, ok := authenticate(mkReq("tok-a"), cfg, p); !ok || c != alice {
		t.Error("tok-a did not select alice's client")
	}
	if c, ok := authenticate(mkReq("tok-b"), cfg, p); !ok || c != bob {
		t.Error("tok-b did not select bob's client")
	}
	if _, ok := authenticate(mkReq("tok-c"), cfg, p); ok {
		t.Error("unknown account token accepted")
	}
	if _, ok := authenticate(mkReq("main "), cfg, p); ok {
		t.Error("whitespace-suffixed token accepted")
	}
	// Open mode with no tokens at all still maps to the default client.
	open := testPool()
	if c, ok := authenticate(httptest.NewRequest(http.MethodPost, "/mcp", nil), guardCfg(""), open); !ok || c != open.Default() {
		t.Error("open mode did not select the default client")
	}
}

func TestGuardAttachesAccountClientToContext(t *testing.T) {
	p, alice, _ := multiAccountPool(t)
	cfg := guardCfg("main")

	var seen *core.Client
	handler := guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := core.ClientFromContext(r.Context())
		if !ok {
			t.Error("guard did not attach a client to the request context")
			return
		}
		seen = c
	}), cfg, p)

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer tok-a")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if seen != alice {
		t.Error("guard attached the wrong client for tok-a")
	}
}

func TestGuardRejectsUnknownAccountToken(t *testing.T) {
	p, _, _ := multiAccountPool(t)
	cfg := guardCfg("main")
	handler := guard(http.NotFoundHandler(), cfg, p)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer tok-x")
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 for unknown account token", rr.Code)
	}
}
