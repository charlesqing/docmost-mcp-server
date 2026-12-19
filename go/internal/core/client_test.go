package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	apperrors "github.com/charlesqing/docmost-mcp-server/go/internal/errors"
)

func cfgFor(baseURL string) config.Config {
	return config.Config{
		BaseURL:     baseURL,
		Email:       "user@test",
		Password:    "pw",
		AuthToken:   "tok",
		SessionPath: tempSessionPath(),
		Safety:      config.DefaultSafetyConfig,
		HTTP:        config.DefaultHTTPConfig,
		Transport:   config.TransportStdio,
	}
}

func tempSessionPath() string {
	dir, err := os.MkdirTemp("", "docmost-test-*")
	if err != nil {
		return filepath.Join(os.TempDir(), "docmost-test-session.json")
	}
	return filepath.Join(dir, "session.json")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestRequestJSONReturnsPayload(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		switch r.URL.Path {
		case "/api/spaces":
			writeJSON(w, 200, `{"items":[{"id":"s1","name":"Wiki","slug":"wiki"}],"meta":{"hasMore":false}}`)
		default:
			writeJSON(w, 404, `{"message":"not found"}`)
		}
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	payload, err := c.RequestJSON(context.Background(), "/spaces", map[string]any{})
	if err != nil {
		t.Fatalf("RequestJSON: %v", err)
	}
	m, ok := payload.(map[string]any)
	if !ok || m["items"] == nil {
		t.Fatalf("payload = %v", payload)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
	// Cookie sent
	// (verified below in retry test)
	_ = m
}

func Test401RetryAfterLogin(t *testing.T) {
	var spacesCalls, loginCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			atomic.AddInt32(&loginCalls, 1)
			w.Header().Add("Set-Cookie", "authToken=fresh; Path=/")
			writeJSON(w, 200, `{"user":{"id":"u1"}}`)
		case "/api/spaces":
			if atomic.LoadInt32(&spacesCalls) == 0 {
				atomic.AddInt32(&spacesCalls, 1)
				writeJSON(w, 401, `{"message":"expired"}`)
				return
			}
			atomic.AddInt32(&spacesCalls, 1)
			writeJSON(w, 200, `{"items":[],"meta":{}}`)
		default:
			writeJSON(w, 404, `{"message":"not found"}`)
		}
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	payload, err := c.RequestJSON(context.Background(), "/spaces", map[string]any{})
	if err != nil {
		t.Fatalf("RequestJSON after retry: %v", err)
	}
	if _, ok := payload.(map[string]any); !ok {
		t.Fatalf("payload = %v", payload)
	}
	if atomic.LoadInt32(&loginCalls) != 1 {
		t.Errorf("login calls = %d, want 1", atomic.LoadInt32(&loginCalls))
	}
	if atomic.LoadInt32(&spacesCalls) != 2 {
		t.Errorf("spaces calls = %d, want 2", atomic.LoadInt32(&spacesCalls))
	}
}

func TestErrorStatusPreserved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/spaces" {
			writeJSON(w, 403, `{"message":"no permission"}`)
			return
		}
		writeJSON(w, 404, `{"message":"not found"}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	_, err := c.RequestJSON(context.Background(), "/spaces", map[string]any{})
	if err == nil {
		t.Fatal("expected error")
	}
	de, ok := err.(*apperrors.DocmostError)
	if !ok {
		t.Fatalf("error type = %T", err)
	}
	if de.Status != 403 {
		t.Errorf("status = %d, want 403", de.Status)
	}
}

func TestResolveSpaceIdBySlug(t *testing.T) {
	var pages int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/spaces" {
			writeJSON(w, 404, `{}`)
			return
		}
		n := atomic.AddInt32(&pages, 1)
		if n == 1 {
			writeJSON(w, 200, `{"items":[{"id":"s1","slug":"a"}],"meta":{"nextCursor":"c2"}}`)
			return
		}
		writeJSON(w, 200, `{"items":[{"id":"s2","slug":"wiki"}],"meta":{}}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	id, err := c.ResolveSpaceId(context.Background(), "wiki")
	if err != nil {
		t.Fatalf("ResolveSpaceId: %v", err)
	}
	if id != "s2" {
		t.Errorf("id = %q, want s2", id)
	}
	if atomic.LoadInt32(&pages) != 2 {
		t.Errorf("pagination pages = %d, want 2", atomic.LoadInt32(&pages))
	}
	// Second lookup hits the cache.
	if _, err := c.ResolveSpaceId(context.Background(), "wiki"); err != nil {
		t.Fatalf("cached lookup: %v", err)
	}
	if atomic.LoadInt32(&pages) != 2 {
		t.Errorf("cache miss after resolve: pages = %d", atomic.LoadInt32(&pages))
	}
}

func TestResolveSpaceIdNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"items":[],"meta":{}}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	_, err := c.ResolveSpaceId(context.Background(), "missing")
	if err == nil || !strings.Contains(err.Error(), "Space not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveSpaceIdUUIDPassthrough(t *testing.T) {
	c := NewClient(cfgFor("http://localhost:1")) // never contacted
	id, err := c.ResolveSpaceId(context.Background(), "123e4567-e89b-12d3-a456-426614174000")
	if err != nil || id != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestAssertWritableVersionGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			writeJSON(w, 200, `{"currentVersion":"0.80.0"}`)
			return
		}
		writeJSON(w, 404, `{}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	_, err := c.AssertWritable(context.Background())
	if err == nil {
		t.Fatal("expected version error for 0.80.0")
	}
	if !strings.Contains(err.Error(), "Upgrade") {
		t.Errorf("err = %v", err)
	}
	// Read-only config short-circuits before the probe.
	c2 := NewClient(cfgFor(srv.URL))
	c2.config.ReadOnly = true
	if _, err := c2.AssertWritable(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "READ_ONLY") {
		t.Fatalf("err = %v", err)
	}
}

func TestAssertWritableOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"currentVersion":"0.98.1"}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	version, err := c.AssertWritable(context.Background())
	if err != nil || version != "0.98.1" {
		t.Fatalf("version=%q err=%v", version, err)
	}
}

func TestSessionInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"currentVersion":"0.98.1"}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	info := c.SessionInfo(context.Background())
	if info["docmostVersion"] != "0.98.1" {
		t.Errorf("docmostVersion = %v", info["docmostVersion"])
	}
	supported, ok := info["markdownWritesSupported"].(bool)
	if !ok || !supported {
		t.Errorf("markdownWritesSupported = %v", info["markdownWritesSupported"])
	}
}

func TestAssertPageEditable(t *testing.T) {
	c := NewClient(cfgFor("http://localhost:1"))
	if err := c.AssertPageEditable(util_json(`{"isLocked":true}`), "p1"); err == nil {
		t.Error("locked page allowed")
	}
	if err := c.AssertPageEditable(util_json(`{"isBase":true}`), "p1"); err == nil {
		t.Error("base page allowed")
	}
	if err := c.AssertPageEditable(util_json(`{"title":"ok"}`), "p1"); err != nil {
		t.Errorf("normal page blocked: %v", err)
	}
}

func util_json(s string) map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(s), &m)
	return m
}
