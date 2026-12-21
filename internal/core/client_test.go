package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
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

// ---------- parity tests ported from src/client.test.ts ----------

const testUUID = "0192f1a2-3b4c-7d5e-8f60-123456789abc"
const testSlug = "aB3dE5fG7h"

func TestUploadFileRefusesRelative(t *testing.T) {
	c := NewClient(cfgFor("http://localhost:1")) // never contacted
	_, err := c.UploadFile(context.Background(), testUUID, "relative.txt")
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolvePageIDUUIDPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s", r.URL.Path)
		writeJSON(w, 500, `{}`)
	}))
	defer srv.Close()
	c := NewClient(cfgFor(srv.URL))
	id, err := c.ResolvePageID(context.Background(), testUUID)
	if err != nil || id != testUUID {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestResolvePageIDBySlug(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		writeJSON(w, 200, `{"id":"`+testUUID+`","slugId":"`+testSlug+`"}`)
	}))
	defer srv.Close()
	c := NewClient(cfgFor(srv.URL))
	id, err := c.ResolvePageID(context.Background(), testSlug)
	if err != nil || id != testUUID {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if !strings.Contains(gotBody, `"pageId":"`+testSlug+`"`) {
		t.Errorf("body = %s", gotBody)
	}
}

func TestResolvePageIDMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `null`)
	}))
	defer srv.Close()
	c := NewClient(cfgFor(srv.URL))
	_, err := c.ResolvePageID(context.Background(), "missing")
	if err == nil || !strings.Contains(err.Error(), "Page not found: missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolvePageIDCaches(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeJSON(w, 200, `{"id":"`+testUUID+`","slugId":"`+testSlug+`"}`)
	}))
	defer srv.Close()
	c := NewClient(cfgFor(srv.URL))
	for i := 0; i < 2; i++ {
		if _, err := c.ResolvePageID(context.Background(), testSlug); err != nil {
			t.Fatalf("resolve: %v", err)
		}
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("calls = %d, want 1", atomic.LoadInt32(&calls))
	}
}

func editTestDoc() map[string]any {
	return util_json(`{
		"type":"doc",
		"content":[
			{"type":"heading","attrs":{"id":"h1","level":2},"content":[{"type":"text","text":"Intro"}]},
			{"type":"paragraph","attrs":{"id":"p1"},"content":[{"type":"text","text":"Hello world."}]},
			{"type":"heading","attrs":{"id":"h2","level":2},"content":[{"type":"text","text":"Next"}]},
			{"type":"paragraph","attrs":{"id":"p2"},"content":[{"type":"text","text":"Keep me."}]}
		]}`)
}

// editTestServer serves /api/version + /pages/info + records /pages/update writes.
func editTestServer(t *testing.T) (*Client, *[]map[string]any) {
	t.Helper()
	var writes []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			writeJSON(w, 200, `{"currentVersion":"0.98.1"}`)
		case "/api/pages/info":
			page := map[string]any{
				"id": testUUID, "slugId": testSlug, "title": "T",
				"updatedAt": "2026-11-21T12:00:00.000Z",
				"content":   editTestDoc(),
			}
			writeJSON(w, 200, mustJSON(page))
		case "/api/pages/update":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			writes = append(writes, body)
			writeJSON(w, 200, `{"id":"`+testUUID+`","slugId":"`+testSlug+`","title":"T","updatedAt":"2026-11-21T12:05:00.000Z"}`)
		default:
			writeJSON(w, 404, `{"message":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := cfgFor(srv.URL)
	cfg.Safety.VerifyWrites = false // skip the readback probe, like TS writeChecked
	c := NewClient(cfg)
	return c, &writes
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func jsonEq(t *testing.T, a, b any) bool {
	t.Helper()
	return mustJSON(a) == mustJSON(b)
}

func TestEditPageSingleWrite(t *testing.T) {
	c, writes := editTestServer(t)
	res, err := c.EditPage(context.Background(), testSlug, []util.PageEdit{
		{Mode: "replace_text", OldText: "Hello world.", NewText: "Hi."},
		{Mode: "insert_after_section", Heading: "Intro", Markdown: "added"},
	}, "")
	if err != nil {
		t.Fatalf("EditPage: %v", err)
	}
	if len(*writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(*writes))
	}
	body := (*writes)[0]
	if body["pageId"] != testUUID || body["format"] != "json" || body["operation"] != "replace" {
		t.Errorf("body = %v", body)
	}
	content := body["content"].(map[string]any)
	blocks := content["content"].([]any)
	if len(blocks) != 5 {
		t.Fatalf("blocks = %d, want 5 (insert added one)", len(blocks))
	}
	if !jsonEq(t, blocks[1], map[string]any{
		"type": "paragraph", "attrs": map[string]any{"id": "p1"},
		"content": []any{map[string]any{"type": "text", "text": "Hi."}},
	}) {
		t.Errorf("edited block = %v", blocks[1])
	}
	// Untouched blocks pass through as read; the insert lands after "Intro".
	inserted, _ := blocks[2].(map[string]any)
	insertedText := ""
	if inserted != nil {
		if parts, ok := inserted["content"].([]any); ok && len(parts) == 1 {
			if part, ok := parts[0].(map[string]any); ok {
				insertedText, _ = part["text"].(string)
			}
		}
	}
	if inserted == nil || inserted["type"] != "paragraph" || insertedText != "added" {
		t.Errorf("inserted block = %v", blocks[2])
	}
	if !jsonEq(t, blocks[3], editTestDoc()["content"].([]any)[2]) {
		t.Errorf("heading block changed: %v", blocks[3])
	}
	if !jsonEq(t, blocks[4], editTestDoc()["content"].([]any)[3]) {
		t.Errorf("last block changed: %v", blocks[4])
	}
	if res["updatedAt"] != "2026-11-21T12:05:00.000Z" {
		t.Errorf("updatedAt = %v", res["updatedAt"])
	}
}

func TestEditPageAbortsOnFailure(t *testing.T) {
	c, writes := editTestServer(t)
	_, err := c.EditPage(context.Background(), testUUID, []util.PageEdit{
		{Mode: "replace_text", OldText: "Hello world.", NewText: "Hi."},
		{Mode: "delete_section", Heading: "Missing"},
	}, "")
	if err == nil || !strings.Contains(err.Error(), "Edit #2 (delete_section) failed") ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
	if len(*writes) != 0 {
		t.Errorf("writes = %d, want 0", len(*writes))
	}
}

func TestEditPageStaleTimestamp(t *testing.T) {
	c, writes := editTestServer(t)
	edit := []util.PageEdit{{Mode: "replace_text", OldText: "Keep me.", NewText: "Kept."}}
	_, err := c.EditPage(context.Background(), testUUID, edit, "2026-11-21T11:59:59.000Z")
	if err == nil || !strings.Contains(err.Error(), "Page changed since") {
		t.Fatalf("err = %v", err)
	}
	if len(*writes) != 0 {
		t.Errorf("writes = %d, want 0", len(*writes))
	}
	if _, err := c.EditPage(context.Background(), testUUID, edit, "2026-11-21T12:00:00Z"); err != nil {
		t.Fatalf("matching timestamp refused: %v", err)
	}
	if len(*writes) != 1 {
		t.Errorf("writes = %d, want 1", len(*writes))
	}
}

func TestEditPageReadOnly(t *testing.T) {
	c, writes := editTestServer(t)
	c.config.ReadOnly = true
	_, err := c.EditPage(context.Background(), testUUID, []util.PageEdit{
		{Mode: "delete_section", Heading: "Intro"},
	}, "")
	if err == nil || !strings.Contains(err.Error(), "DOCMOST_READ_ONLY") {
		t.Fatalf("err = %v", err)
	}
	if len(*writes) != 0 {
		t.Errorf("writes = %d, want 0", len(*writes))
	}
}

func TestApplyEditsRequiresFields(t *testing.T) {
	_, _, err := util.ApplyEdits(editTestDoc(), []util.PageEdit{
		{Mode: "replace_section", Heading: "Intro"},
	})
	if err == nil || !strings.Contains(err.Error(), "Edit #1 (replace_section)") ||
		!strings.Contains(err.Error(), "markdown is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveSpaceIdPaginates100(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			items := make([]string, 100)
			for i := 0; i < 100; i++ {
				items[i] = fmt.Sprintf(`{"id":"id-%d","slug":"space-%d"}`, i, i)
			}
			writeJSON(w, 200, `{"items":[`+strings.Join(items, ",")+`],"meta":{"nextCursor":"c1"}}`)
			return
		}
		writeJSON(w, 200, `{"items":[{"id":"id-100","slug":"space-100"},{"id":"id-101","slug":"space-101"}],"meta":{}}`)
	}))
	defer srv.Close()
	c := NewClient(cfgFor(srv.URL))
	id, err := c.ResolveSpaceId(context.Background(), "space-101")
	if err != nil || id != "id-101" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], `"limit":100`) ||
		!strings.Contains(bodies[1], `"cursor":"c1"`) {
		t.Errorf("bodies = %v", bodies)
	}
	// Cached: resolving again makes no request.
	if _, err := c.ResolveSpaceId(context.Background(), "space-101"); err != nil || len(bodies) != 2 {
		t.Errorf("cache miss: bodies = %d", len(bodies))
	}
}

func TestMarkdownLossesProbesOnce(t *testing.T) {
	c := NewClient(cfgFor("http://localhost:1"))
	probes := 0
	probe := func() (util.Json, error) {
		probes++
		return util.Json{"content": map[string]any{"type": "doc", "content": []any{}}}, nil
	}
	first, err := c.MarkdownLosses(context.Background(), testUUID, "rev-1", probe)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	second, err := c.MarkdownLosses(context.Background(), testUUID, "rev-1", probe)
	if err != nil {
		t.Fatalf("cached probe: %v", err)
	}
	if len(first) != 0 || len(second) != 0 || probes != 1 {
		t.Errorf("probes = %d, losses = %v/%v", probes, first, second)
	}
	if _, err := c.MarkdownLosses(context.Background(), testUUID, "rev-2", probe); err != nil || probes != 2 {
		t.Errorf("probes after new revision = %d, err = %v", probes, err)
	}
}

func TestAPITimeoutInvalid(t *testing.T) {
	t.Setenv("DOCMOST_API_TIMEOUT_MS", "nope")
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		if ce, ok := r.(*apperrors.ConfigError); !ok || !strings.Contains(ce.Error(), "Invalid DOCMOST_API_TIMEOUT_MS") {
			t.Fatalf("panic = %v", r)
		}
	}()
	_ = APITimeoutMs()
}

// TestProbeVersionCallerContextDeadline covers a Docmost that hangs on
// POST /api/version (seen on some releases where the route never responds).
// The 5s startup-probe budget must surface as a caller-context error, not
// the misleading "timed out after 30000ms" client-timeout text.
func TestProbeVersionCallerContextDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second) // hang well past the probe budget
		writeJSON(w, 200, `{"currentVersion":"0.99.0"}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	res := c.ProbeVersion(ctx)
	if res.Error == "" {
		t.Fatal("expected probe error")
	}
	if strings.Contains(res.Error, "30000ms") {
		t.Errorf("error quotes client timeout although the caller deadline fired first: %v", res.Error)
	}
	if !strings.Contains(res.Error, "caller context deadline") {
		t.Errorf("error = %v", res.Error)
	}
	// The failed probe is cached: a later call must not retry the hung server.
	if res2 := c.ProbeVersion(context.Background()); res2.Error != res.Error {
		t.Errorf("cached result changed: %v vs %v", res2.Error, res.Error)
	}
}

// TestProbeVersionConcurrentSingleProbe ensures the mutex-guarded cache
// fires exactly one probe even when the async startup goroutine races
// against live tool calls.
func TestProbeVersionConcurrentSingleProbe(t *testing.T) {
	var calls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		writeJSON(w, 200, `{"currentVersion":"0.98.1"}`)
	}))
	defer srv.Close()

	c := NewClient(cfgFor(srv.URL))
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p := c.ProbeVersion(context.Background()); p.Version != "0.98.1" {
				t.Errorf("version = %q err = %q", p.Version, p.Error)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt64(&calls); got != 1 {
		t.Errorf("probe fired %d times, want 1", got)
	}
}
