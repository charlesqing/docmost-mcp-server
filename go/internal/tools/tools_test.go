package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/go/internal/config"
	"github.com/charlesqing/docmost-mcp-server/go/internal/core"
)

// All 58 tool names from src/tools.ts + src/admin.ts, grouped by toolset.
var allToolsets = map[string][]string{
	"pages": {
		"search_pages", "get_page", "create_page", "update_page", "edit_page",
		"list_pages", "list_child_pages", "duplicate_page", "copy_page_to_space",
		"move_page", "move_page_to_space", "delete_page", "restore_page",
		"list_trash", "get_page_history", "get_history_version", "get_breadcrumbs",
		"get_backlinks", "get_backlinks_count", "export_page", "get_page_tree",
	},
	"spaces": {
		"list_spaces", "get_space", "create_space", "update_space",
		"delete_space", "export_space", "check_space_health",
	},
	"comments":    {"get_comments", "create_comment", "update_comment", "resolve_comment", "delete_comment"},
	"search":      {"search_attachments", "search_suggest"},
	"workspace":   {"get_current_user", "get_workspace_info", "list_workspace_members"},
	"attachments": {"upload_attachment", "get_attachment_info"},
	"labels":      {"list_page_labels", "add_page_labels", "remove_page_label"},
	"members":     {"list_space_members", "add_space_members", "remove_space_member", "update_space_member_role"},
	"favorites":   {"list_favorites", "add_favorite", "remove_favorite"},
	"admin":       {"archive_space", "unarchive_space", "restore_space", "list_trashed_spaces", "set_space_homepage", "get_my_profile", "update_my_profile", "get_my_recent_pages"},
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	t.Setenv("DOCMOST_URL", "http://docmost.test")
	t.Setenv("DOCMOST_AUTH_TOKEN", "tok")
	return config.Load()
}

func newTestServer(t *testing.T, toolsets []string) (*server.MCPServer, *core.Client) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Toolsets = toolsets
	client := core.NewClient(cfg)
	s := server.NewMCPServer("docmost-mcp-server", "test")
	RegisterAll(s, client, toolsets)
	RegisterPromptsAndResources(s)
	return s, client
}

func TestAll58ToolsRegistered(t *testing.T) {
	s, _ := newTestServer(t, nil)
	tools := s.ListTools()
	got := map[string]bool{}
	for name := range tools {
		got[name] = true
	}
	want := 0
	for set, names := range allToolsets {
		want += len(names)
		for _, name := range names {
			if !got[name] {
				t.Errorf("%s: tool %q missing", set, name)
			}
		}
	}
	if len(got) != want {
		extra := []string{}
		for name := range got {
			extra = append(extra, name)
		}
		t.Errorf("got %d tools, want %d; extra: %v", len(got), want, extra)
	}
	// Every tool must declare a name and description.
	for name, st := range tools {
		if name == "" || st.Tool.Description == "" {
			t.Errorf("tool %q lacks name or description", name)
		}
	}
}

func TestToolsetFiltering(t *testing.T) {
	s, _ := newTestServer(t, []string{"favorites", "labels"})
	want := len(allToolsets["favorites"]) + len(allToolsets["labels"])
	if got := len(s.ListTools()); got != want {
		t.Errorf("filtered server has %d tools, want %d", got, want)
	}
}

func TestHints(t *testing.T) {
	s, _ := newTestServer(t, nil)
	tools := s.ListTools()
	check := func(name string, readOnly, destructive bool) {
		st, ok := tools[name]
		if !ok {
			t.Errorf("tool %q not found", name)
			return
		}
		a := st.Tool.Annotations
		if (a.ReadOnlyHint != nil && *a.ReadOnlyHint) != readOnly {
			t.Errorf("%s: readOnlyHint = %v, want %v", name, a.ReadOnlyHint, readOnly)
		}
		if (a.DestructiveHint != nil && *a.DestructiveHint) != destructive {
			t.Errorf("%s: destructiveHint = %v, want %v", name, a.DestructiveHint, destructive)
		}
	}
	check("get_page", true, false)       // read
	check("create_page", false, false)   // write
	check("delete_page", false, true)    // destructive
	check("delete_comment", false, true) // destructive
}

func TestPromptsAndResources(t *testing.T) {
	s, _ := newTestServer(t, nil)
	if prompts := s.ListPrompts(); len(prompts) != 6 {
		t.Errorf("prompts = %d, want 6", len(prompts))
	}
	if resources := s.ListResources(); len(resources) != 2 {
		t.Errorf("resources = %d, want 2", len(resources))
	}
}

// callTool sends a tools/call JSON-RPC message and returns the response.
func callTool(s *server.MCPServer, t *testing.T, name string, args map[string]any) mcp.JSONRPCMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s.HandleMessage(context.Background(), raw)
}

func resultText(msg mcp.JSONRPCMessage) string {
	res, ok := msg.(mcp.JSONRPCResponse)
	if !ok {
		return fmt.Sprintf("%v", msg)
	}
	ctr, ok := res.Result.(*mcp.CallToolResult)
	if !ok {
		return fmt.Sprintf("%v", res.Result)
	}
	parts := make([]string, 0, len(ctr.Content))
	for _, c := range ctr.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		} else {
			parts = append(parts, fmt.Sprintf("%v", c))
		}
	}
	return strings.Join(parts, "\n")
}

func TestWriteToolRefusedInReadOnly(t *testing.T) {
	cfg := testConfig(t)
	cfg.ReadOnly = true
	client := core.NewClient(cfg)
	s := server.NewMCPServer("docmost-mcp-server", "test")
	RegisterAll(s, client, nil)
	RegisterPromptsAndResources(s)

	msg := callTool(s, t, "create_comment", map[string]any{"page_id": "x", "markdown": "hi"})
	res, ok := msg.(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("unexpected message: %v", msg)
	}
	ctr, ok := res.Result.(*mcp.CallToolResult)
	if !ok || !ctr.IsError {
		t.Fatalf("expected error result, got %v", res.Result)
	}
	text := resultText(msg)
	if !strings.Contains(text, "READ_ONLY") {
		t.Errorf("unexpected error text: %s", text)
	}

	// Read tools are not blocked by the gate.
	msg = callTool(s, t, "get_page", map[string]any{"page_id": "x"})
	if res, ok := msg.(mcp.JSONRPCResponse); ok {
		if ctr, ok := res.Result.(*mcp.CallToolResult); ok && ctr.IsError &&
			strings.Contains(resultText(msg), "READ_ONLY") {
			t.Errorf("read tool blocked by read-only gate: %s", resultText(msg))
		}
	}
}
