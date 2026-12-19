package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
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
