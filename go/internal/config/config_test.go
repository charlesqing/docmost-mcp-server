package config

import (
	"strings"
	"testing"
)

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func baseEnv() map[string]string {
	return map[string]string{
		"DOCMOST_URL":      "http://docmost.example.com/",
		"DOCMOST_EMAIL":    "user@example.com",
		"DOCMOST_PASSWORD": "pass",
	}
}

func load(t *testing.T) Config {
	t.Helper()
	return Load()
}

func wantPanic(t *testing.T, fn func(), needle string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", needle)
		}
		if err, ok := r.(error); !ok || !strings.Contains(err.Error(), needle) {
			t.Fatalf("expected panic containing %q, got %v", needle, r)
		}
	}()
	fn()
}

func TestLoadDefaults(t *testing.T) {
	setEnv(t, baseEnv())
	cfg := load(t)
	if cfg.BaseURL != "http://docmost.example.com" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
	if cfg.Transport != TransportStdio {
		t.Errorf("Transport = %q", cfg.Transport)
	}
	if cfg.ReadOnly {
		t.Error("ReadOnly should default false")
	}
	if cfg.Toolsets != nil {
		t.Errorf("Toolsets = %v, want nil (all)", cfg.Toolsets)
	}
	if cfg.HTTP.Port != 3001 || cfg.HTTP.Path != "/mcp" || cfg.HTTP.Host != "127.0.0.1" {
		t.Errorf("HTTP defaults wrong: %+v", cfg.HTTP)
	}
	if cfg.HTTP.SessionTTLms != 30*60*1000 || cfg.HTTP.MaxSessions != 50 {
		t.Errorf("HTTP session defaults wrong: %+v", cfg.HTTP)
	}
	if !cfg.Safety.UntrustedWrap || !cfg.Safety.VerifyWrites || !cfg.Safety.DetectMarkdownLoss {
		t.Errorf("safety flags should default on: %+v", cfg.Safety)
	}
	if cfg.Safety.BusyWindowMs != 60000 {
		t.Errorf("BusyWindowMs = %d", cfg.Safety.BusyWindowMs)
	}
}

func TestLoadTrimsAPIPath(t *testing.T) {
	setEnv(t, baseEnv())
	setEnv(t, map[string]string{"DOCMOST_URL": "http://h.example.com/api/"})
	if cfg := load(t); cfg.BaseURL != "http://h.example.com" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
}

func TestLoadRequiresCredentials(t *testing.T) {
	setEnv(t, map[string]string{"DOCMOST_URL": "http://h"})
	wantPanic(t, func() { Load() }, "Set DOCMOST_EMAIL")
	// token alone is fine
	setEnv(t, map[string]string{"DOCMOST_AUTH_TOKEN": "tok"})
	if cfg := load(t); cfg.AuthToken != "tok" {
		t.Errorf("AuthToken = %q", cfg.AuthToken)
	}
}

func TestLoadReadOnlyFlags(t *testing.T) {
	setEnv(t, baseEnv())
	for _, raw := range []string{"1", "true", "yes", "on", "TRUE"} {
		setEnv(t, map[string]string{"DOCMOST_READ_ONLY": raw})
		if !load(t).ReadOnly {
			t.Errorf("READ_ONLY=%q should be true", raw)
		}
	}
	for _, raw := range []string{"0", "false", "no", "off"} {
		setEnv(t, map[string]string{"DOCMOST_READ_ONLY": raw})
		if load(t).ReadOnly {
			t.Errorf("READ_ONLY=%q should be false", raw)
		}
	}
	setEnv(t, map[string]string{"DOCMOST_READ_ONLY": "maybe"})
	wantPanic(t, func() { Load() }, "Invalid DOCMOST_READ_ONLY")
}

func TestLoadToolsets(t *testing.T) {
	setEnv(t, baseEnv())
	setEnv(t, map[string]string{"DOCMOST_TOOLSETS": "Pages, comments ,"})
	got := load(t).Toolsets
	if len(got) != 2 || got[0] != "pages" || got[1] != "comments" {
		t.Errorf("Toolsets = %v", got)
	}
	setEnv(t, map[string]string{"DOCMOST_TOOLSETS": "pages,nope"})
	wantPanic(t, func() { Load() }, "Unknown DOCMOST_TOOLSETS: nope")
}

func TestLoadTransport(t *testing.T) {
	setEnv(t, baseEnv())
	for _, raw := range []string{"http", "HTTP", "streamable-http", "streamable_http"} {
		setEnv(t, map[string]string{"DOCMOST_TRANSPORT": raw})
		if got := load(t).Transport; got != TransportHTTP {
			t.Errorf("TRANSPORT=%q -> %q", raw, got)
		}
	}
	setEnv(t, map[string]string{"DOCMOST_TRANSPORT": "grpc"})
	wantPanic(t, func() { Load() }, "Unknown DOCMOST_TRANSPORT")
}

func TestLoadHTTPConfig(t *testing.T) {
	setEnv(t, baseEnv())
	setEnv(t, map[string]string{
		"DOCMOST_TRANSPORT":           "http",
		"DOCMOST_HTTP_HOST":           "0.0.0.0",
		"DOCMOST_HTTP_PORT":           "8443",
		"DOCMOST_HTTP_PATH":           "mcp/", // gets a leading slash
		"DOCMOST_HTTP_TOKEN":          "sekret",
		"DOCMOST_HTTP_ALLOWED_HOSTS":  "Wiki.Example.com, localhost",
		"DOCMOST_HTTP_MAX_SESSIONS":   "7",
		"DOCMOST_HTTP_SESSION_TTL_MS": "5000",
	})
	cfg := load(t)
	if cfg.HTTP.Host != "0.0.0.0" || cfg.HTTP.Port != 8443 || cfg.HTTP.Path != "/mcp/" {
		t.Errorf("HTTP = %+v", cfg.HTTP)
	}
	if cfg.HTTP.Token != "sekret" || cfg.HTTP.MaxSessions != 7 || cfg.HTTP.SessionTTLms != 5000 {
		t.Errorf("HTTP = %+v", cfg.HTTP)
	}
	if len(cfg.HTTP.AllowedHosts) != 2 || cfg.HTTP.AllowedHosts[0] != "wiki.example.com" {
		t.Errorf("AllowedHosts = %v", cfg.HTTP.AllowedHosts)
	}
	setEnv(t, map[string]string{"DOCMOST_HTTP_PORT": "0"})
	wantPanic(t, func() { Load() }, "Invalid DOCMOST_HTTP_PORT")
	setEnv(t, map[string]string{"DOCMOST_HTTP_PORT": "8443", "DOCMOST_HTTP_SESSION_TTL_MS": "500"})
	wantPanic(t, func() { Load() }, "Minimum is 1000ms")
}

func TestLoadBusyWindow(t *testing.T) {
	setEnv(t, baseEnv())
	setEnv(t, map[string]string{"DOCMOST_BUSY_WINDOW_MS": "0"})
	if cfg := load(t); cfg.Safety.BusyWindowMs != 0 {
		t.Errorf("BusyWindowMs = %d", cfg.Safety.BusyWindowMs)
	}
	setEnv(t, map[string]string{"DOCMOST_BUSY_WINDOW_MS": "-5"})
	wantPanic(t, func() { Load() }, "Invalid DOCMOST_BUSY_WINDOW_MS")
}
