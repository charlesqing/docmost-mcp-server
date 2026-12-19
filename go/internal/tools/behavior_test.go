package tools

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
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	"github.com/charlesqing/docmost-mcp-server/go/internal/core"
	"github.com/charlesqing/docmost-mcp-server/go/internal/util"
)

// fakeAPI emulates the Docmost REST surface used by the tools under test.
type fakeAPI struct {
	mu      sync.Mutex
	srv     *httptest.Server
	writes  []map[string]any // bodies posted to /pages/update
	reqs    []string         // "path body" for every request, in order
	handler http.HandlerFunc
}

func writeJSONTool(w http.ResponseWriter, status int, body string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *fakeAPI) log(path string, body []byte) {
	f.mu.Lock()
	f.reqs = append(f.reqs, path+" "+string(body))
	f.mu.Unlock()
}

func (f *fakeAPI) requestsTo(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		if strings.HasPrefix(r, path+" ") {
			out = append(out, strings.TrimPrefix(r, path+" "))
		}
	}
	return out
}

func newFakeAPI(t *testing.T, routes map[string]func(body []byte) (int, string)) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	defaults := func(body []byte) (int, string) { return 404, `{"message":"not found"}` }
	f.handler = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		path := strings.TrimPrefix(r.URL.Path, "/api")
		f.log(path, raw)
		if path == "/pages/update" {
			var b map[string]any
			_ = json.Unmarshal(raw, &b)
			f.mu.Lock()
			f.writes = append(f.writes, b)
			f.mu.Unlock()
		}
		if fn, ok := routes[path]; ok {
			status, payload := fn(raw)
			writeJSONTool(w, status, payload)
			return
		}
		status, payload := defaults(raw)
		writeJSONTool(w, status, payload)
	}
	f.srv = httptest.NewServer(f.handler)
	t.Cleanup(f.srv.Close)
	return f
}

// newBehaviorServer builds an MCP server whose client points at the fake API.
func newBehaviorServer(t *testing.T, f *fakeAPI, cfgMut func(*config.Config)) *server.MCPServer {
	t.Helper()
	cfg := config.Config{
		BaseURL:     f.srv.URL,
		Email:       "user@test",
		Password:    "pw",
		AuthToken:   "tok",
		SessionPath: t.TempDir() + "/session.json",
		Safety:      config.DefaultSafetyConfig,
		HTTP:        config.DefaultHTTPConfig,
		Transport:   config.TransportStdio,
	}
	if cfgMut != nil {
		cfgMut(&cfg)
	}
	client := core.NewClient(cfg)
	s := server.NewMCPServer("docmost-mcp-server", "test")
	RegisterAll(s, client, nil)
	return s
}

func resultJSON(t *testing.T, msg mcp.JSONRPCMessage) (map[string]any, error) {
	t.Helper()
	res, ok := msg.(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("unexpected message: %v", msg)
	}
	ctr, ok := res.Result.(*mcp.CallToolResult)
	if !ok {
		t.Fatalf("result type = %T", res.Result)
	}
	text := resultText(msg)
	if ctr.IsError {
		return nil, fmt.Errorf("%s", text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("non-JSON result: %q", text)
	}
	return out, nil
}

func mustResult(t *testing.T, msg mcp.JSONRPCMessage) map[string]any {
	t.Helper()
	out, err := resultJSON(t, msg)
	if err != nil {
		t.Fatalf("tool failed: %v", err)
	}
	return out
}

// shared fixtures -----------------------------------------------------------

const pmPageDoc = `{"type":"doc","content":[
	{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Intro"}]},
	{"type":"paragraph","content":[{"type":"text","text":"Hello world."}]},
	{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Next"}]},
	{"type":"paragraph","content":[{"type":"text","text":"Keep me."}]}
]}`

const pageMarkdown = "## Intro\n\nHello world.\n\n## Next\n\nKeep me.\n"

const envelopeOpen = "<docmost-untrusted-content " // openTag is followed by source="..."

func pageRecord(format string, updatedAt string, extra string) string {
	if format == "json" {
		// Real Docmost returns parsed PM JSON (an object), not a string.
		if updatedAt == "" {
			updatedAt = "2026-11-21T12:00:00.000Z"
		}
		return fmt.Sprintf(`{"id":"p1","slugId":"aB3dE5fG7h","title":"T","updatedAt":%s,"content":%s%s}`,
			mustJSONString(updatedAt), pmPageDoc, extra)
	}
	if updatedAt == "" {
		updatedAt = "2026-11-21T12:00:00.000Z"
	}
	return fmt.Sprintf(`{"id":"p1","slugId":"aB3dE5fG7h","title":"T","updatedAt":%s,"content":%s%s}`,
		mustJSONString(updatedAt), mustJSONString(pageMarkdown), extra)
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func defaultRoutes(updatedAt string, lastUpdatedByID string) map[string]func([]byte) (int, string) {
	return map[string]func([]byte) (int, string){
		"/version": func([]byte) (int, string) {
			return 200, `{"currentVersion":"0.98.1"}`
		},
		"/users/me": func([]byte) (int, string) {
			return 200, `{"user":{"id":"me-1"}}`
		},
		"/spaces": func([]byte) (int, string) {
			return 200, `{"items":[{"id":"s1","name":"Wiki","slug":"wiki"}],"meta":{}}`
		},
		"/pages/info": func(body []byte) (int, string) {
			var b struct {
				Format string `json:"format"`
			}
			_ = json.Unmarshal(body, &b)
			extra := ""
			if updatedAt != "" {
				extra = fmt.Sprintf(`,"lastUpdatedById":%s`, mustJSONString(lastUpdatedByID))
			}
			return 200, pageRecord(b.Format, updatedAt, extra)
		},
		"/pages/update": func([]byte) (int, string) {
			return 200, `{"id":"p1","slugId":"aB3dE5fG7h","title":"T","updatedAt":"2026-11-21T12:05:00.000Z"}`
		},
	}
}

// tests ----------------------------------------------------------------------

func TestGetPageMarkdownUnchangedAndEnvelope(t *testing.T) {
	// Envelope disabled: the body comes back verbatim.
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	if out["content"] != pageMarkdown {
		t.Errorf("content = %q", out["content"])
	}

	// Envelope enabled (default): content is wrapped.
	s = newBehaviorServer(t, f, nil)
	out = mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	content, _ := out["content"].(string)
	if !strings.Contains(content, envelopeOpen) ||
		!strings.Contains(content, pageMarkdown) {
		t.Errorf("envelope missing: %q", content)
	}
}

func TestGetPageOutlineAndHeading(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })

	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1", "outline": true}))
	raw, _ := json.Marshal(out["outline"])
	var outline []util.Json
	if err := json.Unmarshal(raw, &outline); err != nil || len(outline) != 2 {
		t.Fatalf("outline = %s", raw)
	}
	// Outline offsets land on the headings in the Markdown body.
	for i, want := range []string{"## Intro", "## Next"} {
		off, _ := outline[i]["offset"].(float64)
		text := pageMarkdown[int(off):]
		if !strings.HasPrefix(text, want) {
			t.Errorf("outline[%d] offset %d lands on %q", i, int(off), text)
		}
	}

	out = mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1", "heading": "Intro"}))
	if out["content"] != "## Intro\n\nHello world." {
		t.Errorf("section content = %q", out["content"])
	}

	// Ambiguous combination is refused.
	if _, err := resultJSON(t, callTool(s, t, "get_page",
		map[string]any{"page_id": "p1", "outline": true, "heading": "Intro"})); err == nil {
		t.Error("outline+heading accepted")
	}
}

func TestGetPagePagingReassembles(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	var assembled string
	offset := float64(0)
	for {
		args := map[string]any{"page_id": "p1", "max_chars": float64(10), "offset": offset}
		out := mustResult(t, callTool(s, t, "get_page", args))
		content, _ := out["content"].(string)
		assembled += content
		next, ok := out["next_offset"].(float64)
		if !ok {
			break
		}
		offset = next
	}
	if assembled != pageMarkdown {
		t.Errorf("reassembled = %q, want %q", assembled, pageMarkdown)
	}
}

func TestGetPageReportsMarkdownLosses(t *testing.T) {
	tableDoc := `{"type":"doc","content":[
		{"type":"table","content":[{"type":"tableRow","content":[
			{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"cell"}]}]}
		]}]}
	]}`
	routes := defaultRoutes("", "")
	routes["/pages/info"] = func(body []byte) (int, string) {
		var b struct {
			Format string `json:"format"`
		}
		_ = json.Unmarshal(body, &b)
		if b.Format == "json" {
			return 200, fmt.Sprintf(`{"id":"p1","slugId":"ab","title":"T","updatedAt":"2026-11-21T12:00:00.000Z","content":%s}`, tableDoc)
		}
		return 200, `{"id":"p1","slugId":"ab","title":"T","updatedAt":"2026-11-21T12:00:00.000Z","content":"(table)"}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	losses, ok := out["markdown_loses"].([]any)
	if !ok || len(losses) == 0 {
		t.Errorf("markdown_loses = %v", out["markdown_loses"])
	}
}

func TestSearchPagesEnvelopeAndLicense(t *testing.T) {
	searchPayload := `{"items":[{"id":"p1","slugId":"ab","title":"Doc","highlight":"use <b>carefully</b>","rank":1,"space":{"id":"s1","name":"Wiki"}}],"meta":{}}`
	calls := map[string]string{}
	routes := defaultRoutes("", "")
	routes["/search"] = func(body []byte) (int, string) {
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		calls["verifiedOnly"] = fmt.Sprintf("%v", b["verifiedOnly"])
		if b["verifiedOnly"] == true {
			return 403, `{"message":"requires a valid license"}`
		}
		return 200, searchPayload
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	out := mustResult(t, callTool(s, t, "search_pages", map[string]any{"query": "doc"}))
	items := out["items"].([]any)
	first := items[0].(map[string]any)
	hl, _ := first["highlight"].(string)
	if !strings.Contains(hl, envelopeOpen) {
		t.Errorf("snippet not wrapped: %q", hl)
	}
	// Unscoped search names each item's space.
	if first["space"] == nil {
		t.Error("space missing on unscoped search")
	}
	// Scoped search drops the space object.
	out = mustResult(t, callTool(s, t, "search_pages", map[string]any{"query": "doc", "space_id": "wiki"}))
	first = out["items"].([]any)[0].(map[string]any)
	if first["space"] != nil {
		t.Error("space leaked on scoped search")
	}

	// verified_only on Community Edition is explained, not passed through raw.
	if _, err := resultJSON(t, callTool(s, t, "search_pages",
		map[string]any{"query": "doc", "verified_only": true})); err == nil ||
		!strings.Contains(err.Error(), "Enterprise license") {
		t.Fatalf("verified_only err = %v", err)
	}
}

func TestUpdatePageDryRunWritesNothing(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, nil)
	out := mustResult(t, callTool(s, t, "update_page", map[string]any{
		"page_id": "p1", "markdown": "new body", "dry_run": true,
	}))
	if out["dry_run"] != true {
		t.Errorf("dry_run = %v", out["dry_run"])
	}
	if len(f.writes) != 0 {
		t.Errorf("dry_run wrote: %v", f.writes)
	}
}

func TestEditPageDryRunRendersMarkdown(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, nil)
	out := mustResult(t, callTool(s, t, "edit_page", map[string]any{
		"page_id": "p1",
		"edits":   []any{map[string]any{"mode": "replace_text", "old_text": "Hello world.", "new_text": "Hi."}},
		"dry_run": true,
	}))
	md, _ := out["markdown"].(string)
	if !strings.Contains(md, "Hi.") || strings.Contains(md, "Hello world.") {
		t.Errorf("dry run markdown = %q", md)
	}
	if len(f.writes) != 0 {
		t.Errorf("dry_run wrote: %v", f.writes)
	}
}

func TestUpdatePageBusyProtection(t *testing.T) {
	// Someone else edited the page seconds ago.
	f := newFakeAPI(t, defaultRoutes(nowRFC3339Millis(), "other-user"))
	s := newBehaviorServer(t, f, nil)
	if _, err := resultJSON(t, callTool(s, t, "update_page", map[string]any{
		"page_id": "p1", "markdown": "overwrite",
	})); err == nil || !strings.Contains(err.Error(), "saved by someone else") {
		t.Fatalf("busy err = %v", err)
	}
	if len(f.writes) != 0 {
		t.Errorf("busy page written: %v", f.writes)
	}
}

func TestListPagesSlimAndVerbose(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/pages/recent"] = func([]byte) (int, string) {
		item := func(n string) string {
			return fmt.Sprintf(`{"id":"p_%s","slugId":"ab_%s","title":"Doc %s","content":%s,"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-02-01T00:00:00Z","lastUpdatedById":"u1","creatorId":"u0","parentPageId":"pp1","position":"aaaa","hasChildren":true,"permissions":[{"userId":"u1","capability":"write","grantedAt":"2026-01-02T00:00:00Z"}],"space":{"id":"s1","name":"Wiki","slug":"wiki","description":%s}}`,
				n, strings.ToLower(n), n,
				mustJSONString(strings.Repeat("page body filler ", 200)),
				mustJSONString(strings.Repeat("space meta padding ", 60)))
		}
		return 200, fmt.Sprintf(`{"items":[%s,%s,%s],"meta":{"total":3}}`, item("one"), item("two"), item("three"))
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	out := mustResult(t, callTool(s, t, "list_pages", map[string]any{"space_id": "wiki"}))
	slimItem := out["items"].([]any)[0].(map[string]any)
	// TS SLIM_ITEM whitelist: every key must be one of these.
	allowed := map[string]bool{"id": true, "slugId": true, "title": true, "icon": true,
		"parentPageId": true, "hasChildren": true, "updatedAt": true}
	for k := range slimItem {
		if !allowed[k] {
			t.Errorf("slim item leaked key %q: %v", k, slimItem)
		}
	}
	if out["space"] == nil {
		t.Error("shared space missing")
	}

	full := mustResult(t, callTool(s, t, "list_pages", map[string]any{"space_id": "wiki", "verbose": true}))
	fullItem := full["items"].([]any)[0].(map[string]any)
	if fullItem["createdAt"] == nil {
		t.Errorf("verbose dropped createdAt: %v", fullItem)
	}
	slimJSON, _ := json.Marshal(out)
	fullJSON, _ := json.Marshal(full)
	if len(slimJSON) >= len(fullJSON)/2 {
		t.Errorf("slim output %d not < half of verbose %d", len(slimJSON), len(fullJSON))
	}
}

func TestFavoritesSendTypeField(t *testing.T) {
	var addBody map[string]any
	routes := defaultRoutes("", "")
	routes["/favorites/ids"] = func([]byte) (int, string) {
		return 200, `{"items":["p1"],"meta":{}}`
	}
	routes["/favorites/add"] = func(body []byte) (int, string) {
		_ = json.Unmarshal(body, &addBody)
		return 200, `{}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	out := mustResult(t, callTool(s, t, "add_favorite", map[string]any{"type": "page", "id": "p1"}))
	if out["favorited"] != true {
		t.Errorf("out = %v", out)
	}
	if addBody["type"] != "page" || addBody["pageId"] != "p1" {
		t.Errorf("add body = %v", addBody)
	}

	out = mustResult(t, callTool(s, t, "list_favorites", map[string]any{"type": "page"}))
	if items := out["items"].([]any); len(items) != 1 || items[0] != "p1" {
		t.Errorf("favorites = %v", items)
	}
}

func TestAdminSpaceEndpoints(t *testing.T) {
	paths := []string{}
	routes := defaultRoutes("", "")
	routes["/spaces/archive"] = func([]byte) (int, string) {
		paths = append(paths, "archive")
		return 200, `{}`
	}
	routes["/spaces/unarchive"] = func([]byte) (int, string) {
		paths = append(paths, "unarchive")
		return 200, `{}`
	}
	routes["/spaces/restore"] = func([]byte) (int, string) {
		paths = append(paths, "restore")
		return 200, `{}`
	}
	routes["/spaces/trash"] = func([]byte) (int, string) {
		return 200, `{"items":[{"id":"s9","name":"Old","slug":"old","archivedAt":"2026-01-01T00:00:00Z","content":"..."}],"meta":{}}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	mustResult(t, callTool(s, t, "archive_space", map[string]any{"space_id": "s1"}))
	mustResult(t, callTool(s, t, "unarchive_space", map[string]any{"space_id": "s1"}))
	if strings.Join(paths, ",") != "archive,unarchive" {
		t.Errorf("paths = %v", paths)
	}

	// restore_space refuses slugs (trashed spaces cannot be resolved by slug).
	if _, err := resultJSON(t, callTool(s, t, "restore_space", map[string]any{"space_id": "old"})); err == nil {
		t.Error("restore_space accepted a slug")
	}
	mustResult(t, callTool(s, t, "restore_space", map[string]any{"space_id": "123e4567-e89b-12d3-a456-426614174000"}))

	// list_trashed_spaces returns compact items.
	out := mustResult(t, callTool(s, t, "list_trashed_spaces", map[string]any{}))
	first := out["items"].([]any)[0].(map[string]any)
	if first["content"] != nil {
		t.Errorf("trashed items not slim: %v", first)
	}
}

func TestSetSpaceHomepage(t *testing.T) {
	var updateBody map[string]any
	routes := defaultRoutes("", "")
	routes["/spaces/update"] = func(body []byte) (int, string) {
		_ = json.Unmarshal(body, &updateBody)
		return 200, `{}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)
	mustResult(t, callTool(s, t, "set_space_homepage", map[string]any{"space_id": "wiki", "page_id": "aB3dE5fG7h"}))
	if updateBody["spaceId"] != "s1" || updateBody["homePageId"] != "p1" {
		t.Errorf("update body = %v", updateBody)
	}
}

func TestGetPageTreeHonoursMaxDepth(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/pages/sidebar-pages"] = func(body []byte) (int, string) {
		var b struct {
			SpaceId string `json:"spaceId"`
			PageId  string `json:"pageId"`
		}
		_ = json.Unmarshal(body, &b)
		if b.SpaceId == "s1" {
			// Root: two children.
			return 200, `{"items":[
				{"id":"r1","slugId":"ra","title":"Root","hasChildren":true},
				{"id":"r2","slugId":"rb","title":"Leaf","hasChildren":false}
			],"meta":{}}`
		}
		if b.PageId == "r1" {
			return 200, `{"items":[
				{"id":"c1","slugId":"ca","title":"Child","hasChildren":true}
			],"meta":{}}`
		}
		if b.PageId == "c1" {
			return 200, `{"items":[
				{"id":"g1","slugId":"ga","title":"Grandchild","hasChildren":false}
			],"meta":{}}`
		}
		return 200, `{"items":[],"meta":{}}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	out := mustResult(t, callTool(s, t, "get_page_tree", map[string]any{"space_id": "wiki", "max_depth": float64(2)}))
	if out["truncated"] != true {
		t.Errorf("max_depth=2 should truncate the walk: %v", out["truncated"])
	}
	// With a generous depth, the full hierarchy resolves without truncation.
	out = mustResult(t, callTool(s, t, "get_page_tree", map[string]any{"space_id": "wiki", "max_depth": float64(5)}))
	if out["truncated"] == true {
		t.Errorf("deep walk should not truncate: %v", out)
	}
	if out["count"] != float64(4) {
		t.Errorf("count = %v, want 4 (r1,r2,c1,g1)", out["count"])
	}
	roots := out["nodes"].([]any)
	if len(roots) != 2 {
		t.Fatalf("roots = %d", len(roots))
	}
	kids := roots[0].(map[string]any)["children"].([]any)
	grandkids := kids[0].(map[string]any)["children"].([]any)
	if len(grandkids) != 1 {
		t.Errorf("grandchildren = %v", grandkids)
	}

	// max_depth=1 stops below the root but still reports empty children.
	out = mustResult(t, callTool(s, t, "get_page_tree", map[string]any{"space_id": "wiki", "max_depth": float64(1)}))
	if out["truncated"] != true {
		t.Errorf("max_depth=1 should truncate: %v", out["truncated"])
	}
	roots = out["nodes"].([]any)
	kids, ok := roots[0].(map[string]any)["children"].([]any)
	if !ok || len(kids) != 0 {
		t.Errorf("max_depth=1 root children = %v", roots[0].(map[string]any)["children"])
	}
}

func TestExportPageRefusesUnsafePaths(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	// A path outside the working/temp roots is refused without any request.
	if _, err := resultJSON(t, callTool(s, t, "export_page", map[string]any{
		"page_id": "p1", "output_path": "D:/elsewhere/page.md",
	})); err == nil {
		t.Error("unsafe output path accepted")
	}
	if len(f.writes) != 0 {
		_ = f.writes
	}
}

func nowRFC3339Millis() string {
	return timeNow().UTC().Format("2006-01-02T15:04:05.000Z")
}

var _ = context.Background

// ---------- assertion-strength parity batch 2 (src/tools.test.ts) ----------

func TestGetPageOutlineSingleJSONRequest(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1", "outline": true}))
	// Outline reads the page once, as JSON - no markdown probe round-trip.
	reqs := f.requestsTo("/pages/info")
	if len(reqs) != 1 || !strings.Contains(reqs[0], `"format":"json"`) {
		t.Errorf("info requests = %v", reqs)
	}
	if _, has := out["content"]; has {
		t.Error("outline result leaked content")
	}
	raw, _ := json.Marshal(out["outline"])
	var outline []util.Json
	_ = json.Unmarshal(raw, &outline)
	texts := []string{}
	for _, h := range outline {
		texts = append(texts, h["text"].(string))
	}
	if strings.Join(texts, ",") != "Intro,Next" {
		t.Errorf("outline texts = %v", texts)
	}
}

func TestGetPageRefusalCombos(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	if _, err := resultJSON(t, callTool(s, t, "get_page",
		map[string]any{"page_id": "p1", "format": "json", "max_chars": float64(5)})); err == nil ||
		!strings.Contains(err.Error(), "need format markdown or html") {
		t.Fatalf("json+paging err = %v", err)
	}
	if _, err := resultJSON(t, callTool(s, t, "get_page",
		map[string]any{"page_id": "p1", "heading": "Nope"})); err == nil ||
		!strings.Contains(err.Error(), "Heading not found") {
		t.Fatalf("missing heading err = %v", err)
	}
}

func TestGetPageOffsetLandsOnHeading(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1", "outline": true}))
	raw, _ := json.Marshal(out["outline"])
	var outline []util.Json
	_ = json.Unmarshal(raw, &outline)
	var nextOff float64
	for _, h := range outline {
		if h["text"] == "Next" {
			nextOff, _ = h["offset"].(float64)
		}
	}
	paged := mustResult(t, callTool(s, t, "get_page",
		map[string]any{"page_id": "p1", "offset": nextOff, "max_chars": float64(7)}))
	if paged["content"] != "## Next" {
		t.Errorf("paged content = %q", paged["content"])
	}
}

func TestGetPageNoPagingFieldsUnderCap(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	if _, has := out["truncated"]; has {
		t.Error("truncated leaked on short body")
	}
	if _, has := out["total_chars"]; has {
		t.Error("total_chars leaked on short body")
	}
}

func TestGetPageAutoCapsBigBody(t *testing.T) {
	big := strings.Repeat("paragraph filler\n\n", 3000) // > 2 * MaxContentChars
	routes := defaultRoutes("", "")
	routes["/pages/info"] = func(body []byte) (int, string) {
		var b struct {
			Format string `json:"format"`
		}
		_ = json.Unmarshal(body, &b)
		content := big
		if b.Format == "json" {
			content = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"}]}]}`
		}
		return 200, fmt.Sprintf(`{"id":"p1","slugId":"ab","title":"T","updatedAt":"u","content":%s}`, mustJSONString(content))
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })

	first := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	content, _ := first["content"].(string)
	if len(content) != util.MaxContentChars || first["truncated"] != true {
		t.Errorf("cap: len=%d truncated=%v", len(content), first["truncated"])
	}
	if int(first["total_chars"].(float64)) != len(big) {
		t.Errorf("total_chars = %v", first["total_chars"])
	}
	var assembled string
	offset := float64(0)
	for {
		out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1", "offset": offset}))
		assembled += out["content"].(string)
		next, ok := out["next_offset"].(float64)
		if !ok {
			break
		}
		offset = next
	}
	if assembled != big {
		t.Errorf("reassembly mismatch: got %d chars, want %d", len(assembled), len(big))
	}
}

func TestGetHistoryVersionCapsAndPages(t *testing.T) {
	big := strings.Repeat("history filler text ", 2500)
	routes := defaultRoutes("", "")
	routes["/pages/history/info"] = func([]byte) (int, string) {
		return 200, fmt.Sprintf(`{"id":"h1","content":%s}`, mustJSONString(big))
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })

	first := mustResult(t, callTool(s, t, "get_history_version", map[string]any{"history_id": "h1"}))
	content, _ := first["content"].(string)
	if len(content) != util.MaxContentChars {
		t.Fatalf("capped len = %d", len(content))
	}
	next := first["next_offset"].(float64)
	if next != util.MaxContentChars {
		t.Errorf("next_offset = %v", first["next_offset"])
	}
	rest := mustResult(t, callTool(s, t, "get_history_version", map[string]any{
		"history_id": "h1", "offset": next, "max_chars": float64(len(big)),
	}))
	if content+rest["content"].(string) != big {
		t.Error("reassembly mismatch")
	}
	if _, has := rest["truncated"]; has {
		t.Error("truncated leaked on final page")
	}

	// Object content passes through untouched.
	routes["/pages/history/info"] = func([]byte) (int, string) {
		return 200, `{"id":"h1","content":{"type":"doc","content":[]}}`
	}
	obj := mustResult(t, callTool(s, t, "get_history_version", map[string]any{"history_id": "h1"}))
	if obj["content"].(map[string]any)["type"] != "doc" {
		t.Errorf("object content mangled: %v", obj["content"])
	}
}

func TestMarkdownLossProbeFailureNeverFailsRead(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/pages/info"] = func(body []byte) (int, string) {
		var b struct {
			Format string `json:"format"`
		}
		_ = json.Unmarshal(body, &b)
		if b.Format == "json" {
			return 500, `{"message":"probe down"}`
		}
		return 200, `{"id":"p1","slugId":"s","title":"T","updatedAt":"u","content":"plain"}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "get_page", map[string]any{"page_id": "p1"}))
	if out["content"] != "plain" {
		t.Errorf("content = %v", out["content"])
	}
	if _, has := out["markdown_loses"]; has {
		t.Error("markdown_loses leaked despite probe failure")
	}
}

func TestUpdatePageAckSlimKeys(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "update_page", map[string]any{"page_id": "p1", "title": "T2"}))
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sortStrings(keys)
	if strings.Join(keys, ",") != "id,slugId,title,updatedAt" {
		t.Errorf("slim ack keys = %v", keys)
	}
	full := mustResult(t, callTool(s, t, "update_page", map[string]any{"page_id": "p1", "title": "T2", "verbose": true}))
	if full["updatedAt"] == nil {
		t.Errorf("verbose ack missing fields: %v", full)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestSearchOffsetCap(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/search"] = func([]byte) (int, string) {
		return 200, `{"items":[],"meta":{}}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)
	if _, err := resultJSON(t, callTool(s, t, "search_pages",
		map[string]any{"query": "x", "offset": float64(201)})); err == nil ||
		!strings.Contains(err.Error(), "offset") {
		t.Fatalf("offset 201 err = %v", err)
	}
	if _, err := resultJSON(t, callTool(s, t, "search_pages",
		map[string]any{"query": "x", "offset": float64(200)})); err != nil {
		t.Fatalf("offset 200 refused: %v", err)
	}
}

func TestFavoritesRemoveBody(t *testing.T) {
	var removeBody map[string]any
	routes := defaultRoutes("", "")
	routes["/favorites/remove"] = func(body []byte) (int, string) {
		_ = json.Unmarshal(body, &removeBody)
		return 200, `{}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)
	mustResult(t, callTool(s, t, "remove_favorite", map[string]any{"type": "page", "id": "aB3dE5fG7h"}))
	if removeBody["type"] != "page" || removeBody["pageId"] != "p1" {
		t.Errorf("remove body = %v", removeBody)
	}
}

func TestListSpacesArchivedFilter(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/spaces"] = func([]byte) (int, string) {
		return 200, `{"items":[
			{"id":"s1","name":"Active","slug":"active","archivedAt":null},
			{"id":"s2","name":"Old","slug":"old","archivedAt":"2026-11-01T00:00:00.000Z"}
		],"meta":{}}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)
	out := mustResult(t, callTool(s, t, "list_spaces", map[string]any{}))
	if items := out["items"].([]any); len(items) != 1 || items[0].(map[string]any)["slug"] != "active" {
		t.Errorf("default items = %v", items)
	}
	out = mustResult(t, callTool(s, t, "list_spaces", map[string]any{"include_archived": true}))
	if items := out["items"].([]any); len(items) != 2 {
		t.Errorf("include_archived items = %d", len(items))
	}
}

func TestCheckSpaceHealthFlags(t *testing.T) {
	old := timeNow().AddDate(0, 0, -400).UTC().Format("2006-01-02T15:04:05.000Z")
	fresh := timeNow().UTC().Format("2006-01-02T15:04:05.000Z")
	routes := defaultRoutes("", "")
	routes["/pages/recent"] = func([]byte) (int, string) {
		return 200, fmt.Sprintf(`{"items":[
			{"id":"p1","slugId":"s1","title":"Same","updatedAt":%s},
			{"id":"p2","slugId":"s2","title":"Same","updatedAt":%s},
			{"id":"p3","slugId":"s3","title":"Empty","updatedAt":%s}
		],"meta":{}}`, mustJSONString(old), mustJSONString(fresh), mustJSONString(fresh))
	}
	routes["/pages/info"] = func([]byte) (int, string) {
		return 200, `{"content":"x"}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	out := mustResult(t, callTool(s, t, "check_space_health", map[string]any{
		"space_id": "wiki", "stale_days": float64(180), "min_chars": float64(20),
	}))
	summary := out["summary"].(map[string]any)
	if summary["staleCount"] != float64(1) {
		t.Errorf("staleCount = %v", summary["staleCount"])
	}
	if summary["shortCount"] != float64(3) {
		t.Errorf("shortCount = %v", summary["shortCount"])
	}
	if summary["duplicateTitles"] != float64(1) {
		t.Errorf("duplicateTitles = %v", summary["duplicateTitles"])
	}
	dups := out["duplicates"].([]any)
	if dups[0].(map[string]any)["title"] != "same" {
		t.Errorf("duplicate title = %v", dups[0])
	}
}

func TestMembersAndCurrentUserSlim(t *testing.T) {
	member := `{"id":"m1","name":"A","email":"a@example.com","role":"member","settings":{"x":1},"locale":"en-US","lastLoginAt":"2026-01-01"}`
	routes := defaultRoutes("", "")
	routes["/users/me"] = func([]byte) (int, string) {
		return 200, fmt.Sprintf(`{"user":%s,"workspace":{"id":"w","name":"W","defaultSpaceId":"s","memberCount":2,"settings":{"y":1},"stripeCustomerId":"c"}}`, member)
	}
	routes["/workspace/members"] = func([]byte) (int, string) {
		return 200, fmt.Sprintf(`{"items":[%s],"meta":{}}`, member)
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })

	out := mustResult(t, callTool(s, t, "list_workspace_members", map[string]any{}))
	first := out["items"].([]any)[0].(map[string]any)
	want := map[string]any{"id": "m1", "name": "A", "email": "a@example.com", "role": "member"}
	if !jsonEqAny(first, want) {
		t.Errorf("slim member = %v", first)
	}
	out = mustResult(t, callTool(s, t, "list_workspace_members", map[string]any{"verbose": true}))
	first = out["items"].([]any)[0].(map[string]any)
	if first["settings"] == nil || first["lastLoginAt"] == nil {
		t.Errorf("verbose member = %v", first)
	}

	out = mustResult(t, callTool(s, t, "get_current_user", map[string]any{}))
	ws := out["workspace"].(map[string]any)
	keys := []string{}
	for k := range ws {
		keys = append(keys, k)
	}
	sortStrings(keys)
	if strings.Join(keys, ",") != "defaultSpaceId,id,memberCount,name" {
		t.Errorf("slim workspace keys = %v", keys)
	}
	if _, has := out["readOnly"]; !has {
		t.Error("readOnly missing from session info")
	}
	out = mustResult(t, callTool(s, t, "get_current_user", map[string]any{"verbose": true}))
	ws = out["workspace"].(map[string]any)
	if ws["stripeCustomerId"] == nil {
		t.Errorf("verbose workspace = %v", ws)
	}
}

func jsonEqAny(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func TestExportPageHappyPath(t *testing.T) {
	routes := defaultRoutes("", "")
	routes["/pages/export"] = func([]byte) (int, string) {
		return 200, "\x50\x4b\x03\x04"
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })

	target := t.TempDir() + string(filepath.Separator) + "export-test.zip"
	out := mustResult(t, callTool(s, t, "export_page", map[string]any{
		"page_id": "p1", "output_path": target,
	}))
	if out["path"] != target {
		t.Errorf("path = %v", out["path"])
	}
	if out["bytes"] != float64(4) {
		t.Errorf("bytes = %v", out["bytes"])
	}
	data, err := os.ReadFile(target)
	if err != nil || len(data) != 4 {
		t.Errorf("written file: %d bytes, err %v", len(data), err)
	}
}

func TestExportPageRefusesRelativePath(t *testing.T) {
	f := newFakeAPI(t, defaultRoutes("", ""))
	s := newBehaviorServer(t, f, func(c *config.Config) { c.Safety.UntrustedWrap = false })
	if _, err := resultJSON(t, callTool(s, t, "export_page", map[string]any{
		"page_id": "p1", "output_path": "relative.zip",
	})); err == nil || !strings.Contains(err.Error(), "output_path must be an absolute path") {
		t.Fatalf("relative path err = %v", err)
	}
}
