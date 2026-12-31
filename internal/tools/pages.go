package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/safety"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func desc(s string) mcp.ToolOption { return mcp.WithDescription(s) }

func pID(name, d string) mcp.ToolOption {
	return mcp.WithString(name, mcp.Required(), mcp.Description(d))
}

func pStr(name, d string) mcp.ToolOption {
	return mcp.WithString(name, mcp.Description(d))
}

func pStrReq(name, d string) mcp.ToolOption {
	return mcp.WithString(name, mcp.Required(), mcp.Description(d))
}

func pInt(name string) mcp.ToolOption {
	return mcp.WithNumber(name, mcp.Description("1-100"))
}

func pCursor() mcp.ToolOption {
	return mcp.WithString("cursor", mcp.Description("meta.nextCursor"))
}

func pVerbose() mcp.ToolOption {
	return mcp.WithBoolean("verbose", mcp.Description("Full metadata"))
}

func registerPageTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("search_pages", desc("Full-text search for pages the authenticated user can access. Optionally scope to a space. Note: Docmost v0.98.1 bounds offset to 200."),
			pStrReq("query", "Search text"),
			pStr("space_id", "UUID or slug"),
			pInt("limit"), mcp.WithNumber("offset", mcp.Description("Result offset (max 200 on Docmost v0.98.1+)")),
			mcp.WithBoolean("verified_only", mcp.Description("Only verified pages (Docmost v0.98.1+)")),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "query"); err != nil {
				return nil, err
			}
			var spaceID any
			if sid, ok := argOptString(args, "space_id"); ok {
				id, err := client.ResolveSpaceId(ctx, sid)
				if err != nil {
					return nil, err
				}
				spaceID = id
			}
			var verifiedOnly any
			if b, ok := argBool(args, "verified_only"); ok {
				verifiedOnly = b
			}
			body := map[string]any{"query": argString(args, "query")}
			if spaceID != nil {
				body["spaceId"] = spaceID
			}
			if lim, ok := argInt(args, "limit"); ok {
				body["limit"] = float64(lim)
			}
			if off, ok := argInt(args, "offset"); ok {
				if off < 0 || off > 200 {
					return nil, apperrors.NewDocmostError(
						"offset must be between 0 and 200 (Docmost v0.98.1 bounds offset to 200)")
				}
				body["offset"] = float64(off)
			}
			if verifiedOnly != nil {
				body["verifiedOnly"] = verifiedOnly
			}
			payload, err := client.RequestJSON(ctx, "/search", body)
			if err != nil {
				if verifiedOnly == true {
					de, isDe := err.(*apperrors.DocmostError)
					if (isDe && de.Status == 403) || licenseRe.MatchString(err.Error()) {
						return nil, apperrors.NewDocmostError(
							"verified_only requires a Docmost Enterprise license. Community Edition rejects verifiedOnly with HTTP 403. Omit it or set verified_only: false.")
					}
				}
				return nil, err
			}
			result := util.AsItems(payload)
			verbose := boolArg(args, "verbose")
			_, hasSpace := argOptString(args, "space_id")
			items := make([]any, 0, len(result.Items))
			for _, it := range result.Items {
				page, ok := it.(map[string]any)
				if !ok {
					continue
				}
				out := util.Json{
					"id": page["id"], "slugId": page["slugId"], "title": page["title"], "icon": page["icon"],
				}
				if verbose {
					out["spaceId"] = page["spaceId"]
				}
				hl, _ := page["highlight"].(string)
				if client.Safety().UntrustedWrap {
					hl = safety.WrapUntrusted(hl, "search snippet")
				}
				out["highlight"] = hl
				out["rank"] = page["rank"]
				if verbose || !hasSpace {
					out["space"] = page["space"]
				}
				items = append(items, out)
			}
			return util.Json{"items": items, "meta": result.Meta}, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_page", desc("Get page metadata and Markdown body (format=json for ProseMirror). To read less: outline=true lists headings, heading returns one section, max_chars+offset page the body (follow next_offset)."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("format", mcp.Description("Default markdown"), mcp.Enum("markdown", "html", "json")),
			mcp.WithBoolean("outline", mcp.Description("Headings only")),
			mcp.WithString("heading", mcp.Description("One section as Markdown. Text, or '## Text' to pin the level")),
			mcp.WithNumber("max_chars", mcp.Description("Max characters to return")),
			mcp.WithNumber("offset", mcp.Description("Start position")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id"); err != nil {
				return nil, err
			}
			outline := boolArg(args, "outline")
			heading, hasHeading := argOptString(args, "heading")
			wantsDoc := outline || hasHeading
			if outline && hasHeading {
				return nil, apperrors.NewDocmostError("Use either outline or heading, not both")
			}
			format := "markdown"
			if !wantsDoc {
				if f, ok := argOptString(args, "format"); ok {
					format = f
				}
			} else {
				format = "json"
			}
			page, err := client.RequestJSON(ctx, "/pages/info", map[string]any{
				"pageId": argString(args, "page_id"), "format": format,
			})
			if err != nil {
				return nil, err
			}
			record, ok := page.(map[string]any)
			if !ok {
				return nil, apperrors.NewDocmostError("Page not found: " + argString(args, "page_id"))
			}
			content := record["content"]
			var markdownLosses []string
			if client.Safety().DetectMarkdownLoss && format == "markdown" && !wantsDoc {
				losses, lerr := client.MarkdownLosses(ctx, str(record, "id"), record["updatedAt"], func() (util.Json, error) {
					p, err := client.RequestJSON(ctx, "/pages/info", map[string]any{
						"pageId": argString(args, "page_id"), "format": "json"})
					if err != nil {
						return nil, err
					}
					m, _ := p.(map[string]any)
					return m, nil
				})
				if lerr == nil {
					markdownLosses = losses
				}
			}
			if wantsDoc {
				doc := pmDoc(content)
				if outline {
					out := util.PageSummary(record).(util.Json)
					out["outline"] = util.Outline(doc)
					return out, nil
				}
				r, serr := util.FindSection(doc, heading)
				if serr != nil {
					return nil, serr
				}
				content = util.SectionToMarkdown(doc, r)
			}
			paging := util.Json{}
			maxCharsV, okMax := argNumber(args, "max_chars")
			offsetV, okOffset := argNumber(args, "offset")
			paged := okMax || okOffset
			if paged {
				if _, isStr := content.(string); !isStr {
					return nil, apperrors.NewDocmostError("max_chars and offset need format markdown or html")
				}
			}
			text, isStr := content.(string)
			if isStr && (paged || len(text) > util.MaxContentChars) {
				off := int(offsetV)
				maxc := int(maxCharsV)
				sliced := util.SliceContent(text, off, maxc)
				content = sliced["content"]
				for k, v := range sliced {
					if k != "content" {
						paging[k] = v
					}
				}
			}
			safeContent := content
			if client.Safety().UntrustedWrap {
				if s, isStr2 := content.(string); isStr2 {
					source := safety.SanitizeLabel(str(record, "title"), 80)
					if source == "" {
						source = str(record, "slugId")
						if source == "" {
							source = "page"
						}
					}
					safeContent = safety.WrapUntrusted(s, source)
				}
			}
			out := util.PageSummary(record).(util.Json)
			out["content"] = safeContent
			if len(markdownLosses) > 0 {
				out["markdown_loses"] = markdownLosses
			}
			out["creator"] = record["creator"]
			out["lastUpdatedBy"] = record["lastUpdatedBy"]
			for k, v := range paging {
				out[k] = v
			}
			return out, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("create_page", desc("Create a page in a space from Markdown, optionally under a parent."),
			pID("space_id", "UUID or slug"),
			pStrReq("title", "Page title"),
			mcp.WithString("markdown", mcp.Description("Page body as Markdown")),
			mcp.WithString("parent_page_id", mcp.Description("Parent UUID or slugId")),
			mcp.WithString("icon", mcp.Description("Page icon, usually an emoji")),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if _, err := client.AssertWritable(ctx); err != nil {
				return nil, err
			}
			if err := mustArg(args, "space_id", "title"); err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			parentID, _, err := resolvePage(ctx, client, args["parent_page_id"])
			if err != nil {
				return nil, err
			}
			body := map[string]any{
				"spaceId":      spaceID,
				"title":        argString(args, "title"),
				"parentPageId": nilIfEmptyStr(parentID),
				"icon":         nilIfEmptyStr(argString(args, "icon")),
			}
			if md, ok := argOptString(args, "markdown"); ok {
				body["content"] = md
				body["format"] = "markdown"
			}
			created, err := client.RequestJSON(ctx, "/pages/create", body)
			if err != nil {
				return nil, err
			}
			if md, ok := argOptString(args, "markdown"); ok {
				if err := client.ConfirmMarkdownWrite(created, md); err != nil {
					if _, isVer := err.(*apperrors.VersionError); !isVer {
						return nil, err
					}
					createdRecord, _ := created.(map[string]any)
					id, _ := createdRecord["id"].(string)
					if id == "" {
						return nil, err
					}
					updated, uerr := client.RequestJSON(ctx, "/pages/update", map[string]any{
						"pageId": id, "title": argString(args, "title"),
						"content": md, "format": "markdown", "operation": "replace",
					})
					if uerr != nil {
						return nil, uerr
					}
					if cerr := client.ConfirmMarkdownWrite(updated, md); cerr != nil {
						return nil, cerr
					}
					return ack(updated, args), nil
				}
			}
			return ack(created, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("update_page", desc("Update a page title, icon, and/or Markdown body (operation: replace default, append, prepend). For partial edits use edit_page. dry_run previews the change without writing."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("title", mcp.Description("New title")),
			mcp.WithString("icon", mcp.Description("New icon")),
			mcp.WithString("markdown", mcp.Description("New Markdown body")),
			mcp.WithString("operation", mcp.Description("How to apply markdown. Default replace"), mcp.Enum("replace", "append", "prepend")),
			mcp.WithBoolean("dry_run", mcp.Description("Preview only; do not write")),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id"); err != nil {
				return nil, err
			}
			operation := argString(args, "operation")
			if operation == "" {
				operation = "replace"
			}
			markdown, hasMarkdown := argOptString(args, "markdown")
			if hasMarkdown {
				if _, err := client.AssertWritable(ctx); err != nil {
					return nil, err
				}
				current, err := client.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": argString(args, "page_id")})
				if err != nil {
					return nil, err
				}
				record, _ := current.(map[string]any)
				if err := client.AssertPageEditable(record, argString(args, "page_id")); err != nil {
					return nil, err
				}
				if operation == "replace" && client.Safety().BusyWindowMs > 0 {
					editor := client.GetCurrentUserID(ctx)
					if safety.IsPageBusy(record, editor, timeNow(), client.Safety().BusyWindowMs) {
						return nil, safety.BusyPageError(argString(args, "page_id"), client.Safety().BusyWindowMs, record["updatedAt"])
					}
				}
			}
			if boolArg(args, "dry_run") {
				return util.Json{
					"page_id": argString(args, "page_id"), "dry_run": true, "operation": operation,
					"title": args["title"], "icon": args["icon"], "markdown": args["markdown"],
					"note": "Preview only. Nothing was written; drop dry_run to apply.",
				}, nil
			}
			body := map[string]any{"pageId": argString(args, "page_id")}
			if v, ok := args["title"]; ok && v != nil {
				body["title"] = v
			}
			if v, ok := args["icon"]; ok && v != nil {
				body["icon"] = v
			}
			if hasMarkdown {
				body["content"] = markdown
				body["format"] = "markdown"
				body["operation"] = operation
			}
			updated, err := client.RequestJSON(ctx, "/pages/update", body)
			if err != nil {
				return nil, err
			}
			if hasMarkdown {
				if err := client.ConfirmMarkdownWrite(updated, markdown); err != nil {
					return nil, err
				}
				if err := client.VerifyBodyWrite(ctx, argString(args, "page_id"), operation, markdown); err != nil {
					return nil, err
				}
			}
			return ack(updated, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("edit_page", desc("Edit parts of a page, leaving the rest as is. edits run in order, written once; if any fails nothing is written. Modes: replace_text (old_text must match once in one paragraph, or use replace_all), replace_section (keeps the heading, replaces what is under it), insert_after_section (after its subsections), insert_in_section (at=start, or at=end, the default: end of its own body before any subsection), delete_section. heading is the text, or '## Text' to pin the level."),
			pID("page_id", "UUID or slugId"),
			mcp.WithArray("edits", mcp.Required(), mcp.Description("Ordered edits; see description")),
			mcp.WithString("expected_updated_at", mcp.Description("updatedAt from get_page; refused if the page changed since")),
			mcp.WithBoolean("dry_run", mcp.Description("Preview the resulting Markdown without writing")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id"); err != nil {
				return nil, err
			}
			edits := argEditList(args, "edits")
			if len(edits) == 0 {
				return nil, fmt.Errorf("edits must contain at least one edit")
			}
			if boolArg(args, "dry_run") {
				return client.DryRunEdit(ctx, argString(args, "page_id"), edits)
			}
			return client.EditPage(ctx, argString(args, "page_id"), edits, argString(args, "expected_updated_at"))
		})

	addTool(s, client, KindRead,
		mcp.NewTool("list_pages", desc("List pages in a space. view=recent (default) is recently updated pages, not the sidebar tree; view=tree is space-root pages in sidebar order. Use list_child_pages for children."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("view", mcp.Description("recent (default) or tree for sidebar-root pages"), mcp.Enum("recent", "tree")),
			pInt("limit"), pCursor(), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			view := argString(args, "view")
			if view == "" {
				view = "recent"
			}
			path := "/pages/recent"
			if view == "tree" {
				path = "/pages/sidebar-pages"
			}
			payload, err := client.RequestJSON(ctx, path, map[string]any{
				"spaceId": spaceID, "limit": intOr(args, "limit", 50), "cursor": nilIfEmptyStr(argString(args, "cursor")),
			})
			if err != nil {
				return nil, err
			}
			result := util.AsItems(payload)
			out := pageList(result.Items, result.Meta, args)
			out["view"] = view
			return out, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("list_child_pages", desc("List direct child pages of a page, in sidebar order. Omit page_id and pass space_id for space-root pages."),
			mcp.WithString("page_id", mcp.Description("UUID or slugId")),
			mcp.WithString("space_id", mcp.Description("UUID or slug")),
			pInt("limit"), pCursor(), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			pageID, hasPage := argOptString(args, "page_id")
			spaceID, hasSpace := argOptString(args, "space_id")
			if !hasPage && !hasSpace {
				return nil, fmt.Errorf("Provide page_id or space_id")
			}
			body := map[string]any{"limit": intOr(args, "limit", 50), "cursor": nilIfEmptyStr(argString(args, "cursor"))}
			if hasPage {
				id, err := client.ResolvePageID(ctx, pageID)
				if err != nil {
					return nil, err
				}
				body["pageId"] = id
			}
			if hasSpace {
				id, err := client.ResolveSpaceId(ctx, spaceID)
				if err != nil {
					return nil, err
				}
				body["spaceId"] = id
			}
			payload, err := client.RequestJSON(ctx, "/pages/sidebar-pages", body)
			if err != nil {
				return nil, err
			}
			result := util.AsItems(payload)
			return pageList(result.Items, result.Meta, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("duplicate_page", desc("Duplicate a page and its accessible sub-pages within the same space."),
			pID("page_id", "UUID or slugId"), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/duplicate", map[string]any{"pageId": id})
			if err != nil {
				return nil, err
			}
			return copied(payload, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("copy_page_to_space", desc("Copy a page and its accessible sub-pages into a different space."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("space_id", mcp.Required(), mcp.Description("Destination space")),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/duplicate", map[string]any{"pageId": id, "spaceId": spaceID})
			if err != nil {
				return nil, err
			}
			return copied(payload, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("move_page", desc("Move a page under a new parent or to the space root. Position is computed unless you pass an explicit 5-12 character key."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("parent_page_id", mcp.Description("New parent UUID or slugId; null, or omitted with root=true, means space root")),
			mcp.WithBoolean("root", mcp.Description("Move to the space root")),
			mcp.WithString("position", mcp.Description("first, last, or an explicit fractional index")),
			mcp.WithString("after_page_id", mcp.Description("Place after this sibling (UUID or slugId)")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			pageIDValue, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			root := boolArg(args, "root")
			parentRaw, hasParent := argOptString(args, "parent_page_id")
			var parentID any
			if root || (hasParent && parentRaw == "") {
				parentID = nil
			} else if hasParent {
				id, err := client.ResolvePageID(ctx, parentRaw)
				if err != nil {
					return nil, err
				}
				parentID = id
			}
			afterID, _, err := resolvePage(ctx, client, args["after_page_id"])
			if err != nil {
				return nil, err
			}
			position, err := client.ComputeMovePosition(ctx, core.MovePositionInput{
				PageID:       pageIDValue,
				ParentPageID: parentIDStr(parentID),
				Position:     argString(args, "position"),
				AfterPageID:  afterID,
			})
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/pages/move", map[string]any{
				"pageId": pageIDValue, "parentPageId": parentID, "position": position,
			})
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("move_page_to_space", desc("Move a page and its accessible sub-pages to a different space."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("space_id", mcp.Required(), mcp.Description("Destination space")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/pages/move-to-space", map[string]any{"pageId": id, "spaceId": spaceID})
		})

	addTool(s, client, KindDestructive,
		mcp.NewTool("delete_page", desc("Move a page to trash, or permanently delete it. Permanent delete requires space admin."),
			pID("page_id", "UUID or slugId"),
			mcp.WithBoolean("permanently", mcp.Description("Delete forever instead of trashing")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			pageIDValue, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			permanently := boolArg(args, "permanently")
			if _, err := client.RequestJSON(ctx, "/pages/delete", map[string]any{
				"pageId": pageIDValue, "permanentlyDelete": permanently,
			}); err != nil {
				return nil, err
			}
			return util.Json{"pageId": pageIDValue, "deleted": true, "permanent": permanently}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("restore_page", desc("Restore a soft-deleted page from trash."),
			pID("page_id", "UUID or slugId"), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/restore", map[string]any{"pageId": id})
			if err != nil {
				return nil, err
			}
			return ack(payload, args), nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("list_trash", desc("List soft-deleted pages in a space."),
			pID("space_id", "UUID or slug"), pInt("limit"), pCursor(), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/trash", map[string]any{
				"spaceId": spaceID, "limit": intOr(args, "limit", 50), "cursor": nilIfEmptyStr(argString(args, "cursor")),
			})
			if err != nil {
				return nil, err
			}
			result := util.AsItems(payload)
			return pageList(result.Items, result.Meta, args), nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_page_history", desc("List revision history for a page."),
			pID("page_id", "UUID or slugId"), pInt("limit"), pCursor(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, _, err := resolvePage(ctx, client, args["page_id"])
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/history", map[string]any{
				"pageId": id, "limit": intOr(args, "limit", 20), "cursor": nilIfEmptyStr(argString(args, "cursor")),
			})
			if err != nil {
				return nil, err
			}
			return payload, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_history_version", desc("Get a specific page history version by history ID."),
			mcp.WithString("history_id", mcp.Required(), mcp.Description("History version UUID")),
			mcp.WithNumber("max_chars", mcp.Description("Max characters to return")),
			mcp.WithNumber("offset", mcp.Description("Start position")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "history_id"); err != nil {
				return nil, err
			}
			version, err := client.RequestJSON(ctx, "/pages/history/info", map[string]any{"historyId": argString(args, "history_id")})
			if err != nil {
				return nil, err
			}
			record, _ := version.(map[string]any)
			content, _ := record["content"].(string)
			_, okMax := argNumber(args, "max_chars")
			_, okOffset := argNumber(args, "offset")
			if content != "" && (okMax || okOffset || len(content) > util.MaxContentChars) {
				out := util.Json{}
				for k, v := range record {
					out[k] = v
				}
				maxChars, _ := argInt(args, "max_chars")
				offset, _ := argInt(args, "offset")
				sliced := util.SliceContent(content, offset, maxChars)
				for k, v := range sliced {
					out[k] = v
				}
				return out, nil
			}
			return version, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_breadcrumbs", desc("Get the ancestor path from space root to a page."),
			pID("page_id", "UUID or slugId"), pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			path, err := client.RequestJSON(ctx, "/pages/breadcrumbs", map[string]any{"pageId": id})
			if err != nil {
				return nil, err
			}
			if !boolArg(args, "verbose") {
				if items, ok := path.([]any); ok {
					out := make([]any, 0, len(items))
					for _, it := range items {
						out = append(out, util.Pick(it, []string{"id", "slugId", "title", "icon"}))
					}
					return out, nil
				}
			}
			return path, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_backlinks", desc("List incoming or outgoing page links."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("direction", mcp.Required(), mcp.Enum("incoming", "outgoing")),
			pInt("limit"), pCursor(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/pages/backlinks", map[string]any{
				"pageId": id, "direction": argString(args, "direction"),
				"limit": intOr(args, "limit", 50), "cursor": nilIfEmptyStr(argString(args, "cursor")),
			})
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_backlinks_count", desc("Count incoming and outgoing links for a page without listing them."),
			pID("page_id", "UUID or slugId"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			id, err := requirePage(ctx, client, args)
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/pages/backlinks-count", map[string]any{"pageId": id})
		})

	addTool(s, client, KindRead,
		mcp.NewTool("export_page", desc("Export a page to output_path or a temp file and return the path. Without children usually .md/.html; include_children gives a zip."),
			pID("page_id", "UUID or slugId"),
			mcp.WithString("format", mcp.Description("markdown or html"), mcp.Enum("markdown", "html")),
			mcp.WithBoolean("include_children", mcp.Description("Include child pages as a zip")),
			mcp.WithBoolean("include_attachments", mcp.Description("Include attachments in the zip")),
			mcp.WithString("output_path", mcp.Description("Where to write the file")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			pageIDValue, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			format := argString(args, "format")
			if format == "" {
				format = "markdown"
			}
			body := map[string]any{"pageId": pageIDValue, "format": format}
			if b, ok := argBool(args, "include_children"); ok {
				body["includeChildren"] = b
			}
			if b, ok := argBool(args, "include_attachments"); ok {
				body["includeAttachments"] = b
			}
			if out := argString(args, "output_path"); out != "" {
				// Validate before any request, like the TS server.
				if _, err := safeExportPath(out); err != nil {
					return nil, err
				}
			}
			return exportZip(ctx, client, "/pages/export", body, argString(args, "output_path"), "page-"+pageIDValue)
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_page_tree", desc("Read the page hierarchy of a space in one call (recursive sidebar tree). max_depth and max_nodes bound the result; truncated=true when a bound stops the walk. Each level reads at most 100 sibling pages."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("page_id", mcp.Description("Start at this page instead of space root")),
			mcp.WithNumber("max_depth", mcp.Description("Max nesting depth (default 5)")),
			mcp.WithNumber("max_nodes", mcp.Description("Max pages to include (default 200)")),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			maxDepth := intOr(args, "max_depth", 5)
			maxNodes := intOr(args, "max_nodes", 200)
			space, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			rootID := ""
			if pid, ok := argOptString(args, "page_id"); ok {
				rootID, err = client.ResolvePageID(ctx, pid)
				if err != nil {
					return nil, err
				}
			}
			verbose := boolArg(args, "verbose")
			count := 0
			truncated := false

			var build func(parentID string, depth int) ([]any, error)
			build = func(parentID string, depth int) ([]any, error) {
				if depth > maxDepth || count >= maxNodes {
					truncated = true
					return []any{}, nil
				}
				body := map[string]any{"limit": 100}
				if parentID != "" {
					body["pageId"] = parentID
				} else {
					body["spaceId"] = space
				}
				payload, err := client.RequestJSON(ctx, "/pages/sidebar-pages", body)
				if err != nil {
					return nil, err
				}
				result := util.AsItems(payload)
				if len(result.Items) >= 100 {
					truncated = true
				}
				out := []any{}
				type subtree struct {
					node util.Json
					id   string
				}
				var subtrees []subtree
				for _, item := range result.Items {
					if count >= maxNodes {
						truncated = true
						break
					}
					count++
					p, ok := item.(map[string]any)
					if !ok {
						continue
					}
					var node util.Json
					if verbose {
						s := util.PageSummary(p).(util.Json)
						s["hasChildren"] = p["hasChildren"]
						node = s
					} else {
						node = util.Pick(p, []string{"id", "slugId", "title", "icon", "position", "hasChildren", "updatedAt"})
					}
					if hasChildren, _ := p["hasChildren"].(bool); hasChildren {
						id, _ := p["id"].(string)
						subtrees = append(subtrees, subtree{node: node, id: id})
					}
					out = append(out, node)
				}
				err = util.Pooled(8, len(subtrees), func(i int) error {
					children, berr := build(subtrees[i].id, depth+1)
					if berr != nil {
						return berr
					}
					subtrees[i].node["children"] = children
					return nil
				})
				if err != nil {
					return nil, err
				}
				return out, nil
			}

			nodes, err := build(rootID, 1)
			if err != nil {
				return nil, err
			}
			return util.Json{
				"spaceId": space, "rootId": nilIfEmptyStr(rootID), "maxDepth": maxDepth,
				"nodes": nodes, "count": count, "truncated": truncated,
			}, nil
		})
}

func requirePage(ctx context.Context, client *core.Client, args map[string]any) (string, error) {
	id, err := client.ResolvePageID(ctx, argString(args, "page_id"))
	if err != nil {
		return "", err
	}
	return id, nil
}

func boolArg(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

func intOr(args map[string]any, key string, fallback int) int {
	if v, ok := argInt(args, key); ok {
		return v
	}
	return fallback
}

func nilIfEmptyStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func parentIDStr(v any) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func pmDoc(content any) util.Json {
	switch v := content.(type) {
	case string:
		var doc util.Json
		if err := json.Unmarshal([]byte(v), &doc); err == nil {
			return doc
		}
	case map[string]any:
		return v
	}
	return util.Json{}
}

func timeNow() time.Time { return time.Now() }

