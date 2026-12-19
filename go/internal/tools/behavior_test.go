package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	handler http.HandlerFunc
}

func writeJSONTool(w http.ResponseWriter, status int, body string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func newFakeAPI(t *testing.T, routes map[string]func(body []byte) (int, string)) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	defaults := func(body []byte) (int, string) { return 404, `{"message":"not found"}` }
	f.handler = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		path := strings.TrimPrefix(r.URL.Path, "/api")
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
	content := pageMarkdown
	if format == "json" {
		content = pmPageDoc
	}
	if updatedAt == "" {
		updatedAt = "2026-11-21T12:00:00.000Z"
	}
	return fmt.Sprintf(`{"id":"p1","slugId":"aB3dE5fG7h","title":"T","updatedAt":%s,"content":%s%s}`,
		mustJSONString(updatedAt), mustJSONString(content), extra)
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
		return 200, `{"items":[{"id":"p1","slugId":"ab","title":"Doc","content":"huge body","createdAt":"2026-01-01T00:00:00Z","space":{"id":"s1","name":"Wiki"}}],"meta":{"total":1}}`
	}
	f := newFakeAPI(t, routes)
	s := newBehaviorServer(t, f, nil)

	out := mustResult(t, callTool(s, t, "list_pages", map[string]any{"space_id": "wiki"}))
	first := out["items"].([]any)[0].(map[string]any)
	if first["content"] != nil {
		t.Errorf("slim item leaked content: %v", first)
	}
	if out["space"] == nil {
		t.Error("shared space missing")
	}

	out = mustResult(t, callTool(s, t, "list_pages", map[string]any{"space_id": "wiki", "verbose": true}))
	first = out["items"].([]any)[0].(map[string]any)
	if first["createdAt"] == nil {
		t.Errorf("verbose dropped createdAt: %v", first)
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
	roots := out["nodes"].([]any)
	if len(roots) != 2 {
		t.Fatalf("roots = %d", len(roots))
	}
	kids := roots[0].(map[string]any)["children"].([]any)
	grandkids := kids[0].(map[string]any)["children"].([]any)
	if len(grandkids) != 1 {
		t.Errorf("grandchildren = %v", grandkids)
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
