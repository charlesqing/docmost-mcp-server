// Package tools registers the 58 MCP tools. Port of src/tools.ts + src/admin.ts
// (v0.1.2). Tool names, endpoints, slim/verbose shapes and error wording follow
// the TS implementation.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/metrics"
	"github.com/charlesqing/docmost-mcp-server/internal/safety"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

// longRequestTimeoutMs matches the TS constant for exports.
const longRequestTimeoutMs = 120_000

// Kind mirrors TS ToolKind for MCP hint annotations.
type Kind int

const (
	KindRead Kind = iota
	KindWrite
	KindDestructive
)

func applyHints(tool mcp.Tool, kind Kind) mcp.Tool {
	ro := kind == KindRead
	de := kind == KindDestructive
	tool.Annotations.ReadOnlyHint = &ro
	tool.Annotations.DestructiveHint = &de
	return tool
}

// wrap builds a handler: write/destructive tools check the read-only gate,
// results are serialised like TS textResult, errors become isError results.
// Every invocation is recorded into metrics.Default regardless of transport.
// The account client is resolved per request from the transport-selected
// context (HTTP multi-account); stdio falls back to the registered client.
func wrap(client *core.Client, kind Kind, toolName string,
	fn func(ctx context.Context, client *core.Client, args map[string]any) (any, error)) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		start := time.Now()
		status := "ok"
		defer func() {
			metrics.Default.IncCounter("docmost_mcp_tool_calls_total",
				map[string]string{"tool": toolName, "status": status})
			metrics.Default.ObserveDuration("docmost_mcp_tool_duration_seconds",
				map[string]string{"tool": toolName}, time.Since(start))
			// Tool handlers may use must() for short error flow; keep panics local.
			if r := recover(); r != nil {
				status = "error"
				if e, ok := r.(error); ok {
					result, err = mcp.NewToolResultError(e.Error()), nil
				} else {
					result, err = mcp.NewToolResultError(fmt.Sprintf("%v", r)), nil
				}
			}
		}()
		resolved, ok := core.ClientFromContext(ctx)
		if !ok {
			resolved = client
		}
		args := req.GetArguments()
		if kind != KindRead {
			if err := resolved.AssertMutable(); err != nil {
				status = "error"
				return mcp.NewToolResultError(err.Error()), nil
			}
		}
		result0, err := fn(ctx, resolved, args)
		if err != nil {
			status = "error"
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(util.TextResult(result0)), nil
	}
}

func addTool(s *server.MCPServer, client *core.Client, kind Kind, tool mcp.Tool,
	fn func(ctx context.Context, client *core.Client, args map[string]any) (any, error)) {
	s.AddTool(applyHints(tool, kind), wrap(client, kind, tool.Name, fn))
}

// ---- argument helpers (JSON decode makes numbers float64) ----

func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func argOptString(args map[string]any, key string) (string, bool) {
	s, ok := args[key].(string)
	return s, ok && s != ""
}

func argNumber(args map[string]any, key string) (float64, bool) {
	switch v := args[key].(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func argInt(args map[string]any, key string) (int, bool) {
	f, ok := argNumber(args, key)
	return int(f), ok
}

func argOptInt(args map[string]any, key string) (int, bool, bool) {
	f, ok := argNumber(args, key)
	return int(f), ok, ok
}

func argBool(args map[string]any, key string) (bool, bool) {
	b, ok := args[key].(bool)
	return b, ok
}

func argStringList(args map[string]any, key string) []string {
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}

func argEditList(args map[string]any, key string) []util.PageEdit {
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]util.PageEdit, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		edit := util.PageEdit{Mode: str(m, "mode")}
		edit.OldText, _ = m["old_text"].(string)
		edit.NewText, _ = m["new_text"].(string)
		edit.ReplaceAll, _ = m["replace_all"].(bool)
		edit.Heading, _ = m["heading"].(string)
		edit.Markdown, _ = m["markdown"].(string)
		edit.At, _ = m["at"].(string)
		out = append(out, edit)
	}
	return out
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func mustArg(args map[string]any, keys ...string) error {
	for _, k := range keys {
		if v, ok := args[k]; !ok || v == nil || fmt.Sprintf("%v", v) == "" {
			return fmt.Errorf("missing required argument: %s", k)
		}
	}
	return nil
}

// ---- shared result shapes ----

func ack(page any, args map[string]any) any {
	if b, ok := argBool(args, "verbose"); ok && b {
		return util.PageSummary(page)
	}
	return util.PageAck(page)
}

func copied(page any, args map[string]any) any {
	if b, ok := argBool(args, "verbose"); ok && b {
		return page
	}
	out := util.PageAck(page)
	record := util.Pick(page, []string{"parentPageId", "childPageIds"})
	for k, v := range record {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

func pageList(items []any, meta util.Json, args map[string]any) util.Json {
	if b, ok := argBool(args, "verbose"); ok && b {
		summaries := make([]any, 0, len(items))
		for _, it := range items {
			summaries = append(summaries, util.PageSummary(it))
		}
		return util.Json{"items": summaries, "meta": meta}
	}
	var space any
	if len(items) > 0 {
		if m, ok := items[0].(map[string]any); ok {
			space = m["space"]
		}
	}
	slim := make([]any, 0, len(items))
	for _, it := range items {
		slim = append(slim, util.SlimPage(it))
	}
	out := util.Json{"items": slim, "meta": meta}
	if space != nil {
		out["space"] = space
	}
	return out
}

func spaceSummary(space any) any {
	record, ok := space.(map[string]any)
	if !ok {
		return map[string]any{"space": space}
	}
	keys := []string{"id", "name", "slug", "description", "hostname",
		"createdAt", "updatedAt", "membership", "memberCount"}
	out := util.Json{}
	for _, k := range keys {
		out[k] = record[k]
	}
	return out
}

func commentSummary(comment any) util.Json {
	record, ok := comment.(map[string]any)
	if !ok {
		return util.Json{"comment": comment}
	}
	inner := record
	if nested, ok := record["comment"].(map[string]any); ok {
		inner = nested
	}
	content := anyOf(inner, "content", "json", "body")
	keys := []string{"id", "pageId", "parentCommentId", "type", "creatorId",
		"createdAt", "updatedAt", "editedAt", "resolvedAt"}
	out := util.Json{}
	for _, k := range keys {
		out[k] = inner[k]
	}
	out["content"] = util.ProseMirrorToMarkdown(content)
	out["creator"] = inner["creator"]
	return out
}

func anyOf(m util.Json, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func hydrateComment(ctx context.Context, client *core.Client, item any) util.Json {
	summary := commentSummary(item)
	id, ok := summary["id"].(string)
	if !ok || id == "" {
		return summary
	}
	fresh, err := client.RequestJSON(ctx, "/comments/info", map[string]any{"commentId": id})
	if err != nil {
		return summary
	}
	return commentSummary(fresh)
}

func attachmentSearchError(err error) error {
	de, ok := err.(*apperrors.DocmostError)
	message := err.Error()
	if ok {
		if de.Status == 403 || licenseRe.MatchString(message) {
			return apperrors.NewDocmostError(
				"search_attachments requires a Docmost Enterprise license. Community Edition cannot search attachments through this endpoint (HTTP 403). Use get_attachment_info if you already have an attachment id.")
		}
	}
	if licenseRe.MatchString(message) {
		return apperrors.NewDocmostError(
			"search_attachments requires a Docmost Enterprise license. Community Edition cannot search attachments through this endpoint (HTTP 403). Use get_attachment_info if you already have an attachment id.")
	}
	return err
}

// slimItems maps items through slim unless verbose (TS slimItems).
func slimItems(payload any, slim func(any) util.Json, args map[string]any) any {
	result := util.AsItems(payload)
	if b, ok := argBool(args, "verbose"); ok && b {
		return util.Json{"items": result.Items, "meta": result.Meta}
	}
	mapped := make([]any, 0, len(result.Items))
	for _, it := range result.Items {
		mapped = append(mapped, slim(it))
	}
	return util.Json{"items": mapped, "meta": result.Meta}
}

func resolvePage(ctx context.Context, client *core.Client, value any) (string, bool, error) {
	s, ok := value.(string)
	if !ok || s == "" {
		return "", false, nil
	}
	id, err := client.ResolvePageID(ctx, s)
	return id, true, err
}

func resolveSpace(ctx context.Context, client *core.Client, value any) (string, error) {
	s, _ := value.(string)
	return client.ResolveSpaceId(ctx, s)
}

// exportZip fetches an export and writes it under the safe roots (TS exportZip).
func exportZip(ctx context.Context, client *core.Client, path string, body map[string]any, outputPath, fallbackName string) (util.Json, error) {
	resp, err := client.RequestRaw(ctx, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Cap the download so a huge or runaway export cannot OOM the process;
	// 512 MiB is far above any realistic page/space archive.
	const maxExportBytes = 512 << 20
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxExportBytes+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxExportBytes {
		return nil, apperrors.NewDocmostError("export archive exceeds the 512 MiB download cap")
	}
	fileName := util.ExportFileName(resp.Header.Get("Content-Disposition"), resp.Header.Get("Content-Type"), payload, fallbackName)
	// Same confinement as upload_attachment: page content can carry injection
	// instructions, so output_path must never escape the working/temp roots.
	var dest string
	if outputPath != "" {
		dest, err = safeExportPath(outputPath)
		if err != nil {
			return nil, err
		}
	} else {
		dest = filepath.Join(os.TempDir(), fileName)
	}
	if dir := filepath.Dir(dest); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(dest, payload, 0o600); err != nil {
		return nil, err
	}
	return util.Json{
		"path":       dest,
		"fileName":   fileName,
		"bytes":      float64(len(payload)),
		"contentType": resp.Header.Get("Content-Type"),
	}, nil
}

// safeExportPath refuses output paths outside the working/temp roots.
func safeExportPath(outputPath string) (string, error) {
	if !filepath.IsAbs(outputPath) {
		return "", apperrors.NewDocmostError("output_path must be an absolute path")
	}
	resolved, err := filepath.Abs(outputPath)
	if err != nil {
		return "", err
	}
	real := resolved
	if r, err := filepath.EvalSymlinks(resolved); err == nil {
		real = r
	}
	cwd, _ := os.Getwd()
	roots := []string{absPath(cwd), absPath(os.TempDir())}
	for _, root := range roots {
		if real == root || strings.HasPrefix(real, root+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", apperrors.NewDocmostError(
		"Refusing to write exports outside the server working directory or OS temp directory")
}

func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// must unwraps (value, err) pairs inside tool handlers; wrap recovers it.
func must(payload any, err error) any {
	if err != nil {
		panic(err)
	}
	return payload
}

func mapAll(items []any, fn func(any) any) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, fn(it))
	}
	return out
}

// exportZipWithTimeout mirrors TS exportZip's LONG_REQUEST_TIMEOUT_MS window.
func exportZipWithTimeout(ctx context.Context, client *core.Client, path string, body map[string]any, outputPath, fallbackName string) (util.Json, error) {
	ctx2, cancel := context.WithTimeout(ctx, longRequestTimeoutMs*time.Millisecond)
	defer cancel()
	return exportZip(ctx2, client, path, body, outputPath, fallbackName)
}

func safetyParseTime(s string) (time.Time, bool) {
	return safety.ParseTime(s)
}

var licenseRe = regexp.MustCompile(`(?i)requires a valid license`)

// ToolsetRegistry registers every toolset in the fixed TS order.
func RegisterAll(s *server.MCPServer, client *core.Client, toolsets []string) {
	type entry struct {
		name   string
		register func(*server.MCPServer, *core.Client)
	}
	all := []entry{
		{"pages", registerPageTools},
		{"spaces", registerSpaceTools},
		{"comments", registerCommentTools},
		{"search", registerSearchTools},
		{"workspace", registerWorkspaceTools},
		{"attachments", registerAttachmentTools},
		{"labels", registerLabelTools},
		{"members", registerMemberTools},
		{"favorites", registerFavoriteTools},
		{"admin", registerAdminExtras},
	}
	selected := map[string]bool{}
	if len(toolsets) == 0 {
		for _, e := range all {
			e.register(s, client)
		}
		return
	}
	for _, name := range toolsets {
		selected[name] = true
	}
	for _, e := range all {
		if selected[e.name] {
			e.register(s, client)
		}
	}
}

var _ = safety.WrapUntrusted
