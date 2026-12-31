package tools

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func pIntOpt(name, d string) mcp.ToolOption {
	return mcp.WithNumber(name, mcp.Description(d))
}

func registerSpaceTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("list_spaces", desc("List spaces the authenticated user can access. Archived spaces are hidden by default; set include_archived to show them."),
			pInt("limit"), pCursor(),
			mcp.WithBoolean("include_archived", mcp.Description("Include archived spaces")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			result := util.AsItems(must(client.RequestJSON(ctx, "/spaces", map[string]any{
				"limit":  float64(intOr(args, "limit", 100)),
				"cursor": nilIfEmptyStr(argString(args, "cursor")),
			})))
			items := make([]any, 0, len(result.Items))
			for _, item := range result.Items {
				space, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if b, ok := argBool(args, "include_archived"); ok && b {
					items = append(items, item)
					continue
				}
				if space["archivedAt"] == nil {
					items = append(items, item)
				}
			}
			return util.Json{"items": mapAll(items, spaceSummary), "meta": result.Meta}, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_space", desc("Get details for a space, including the current user's membership."),
			pID("space_id", "UUID or slug"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/spaces/info", map[string]any{"spaceId": id})
			if err != nil {
				return nil, err
			}
			return spaceSummary(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("create_space", desc("Create a space. Slug is generated from the name if omitted. Requires permission to manage spaces."),
			pStrReq("name", "Space name (2-100 chars)"),
			pStr("slug", "Space slug (2-100 chars)"),
			pStr("description", "Space description"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "name"); err != nil {
				return nil, err
			}
			name := argString(args, "name")
			slug, hasSlug := argOptString(args, "slug")
			if !hasSlug {
				slug = util.Slugify(name)
			}
			payload, err := client.RequestJSON(ctx, "/spaces/create", map[string]any{
				"name":        name,
				"slug":        slug,
				"description": nilIfEmptyStr(argString(args, "description")),
			})
			if err != nil {
				return nil, err
			}
			return spaceSummary(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("update_space", desc("Update a space name, slug, or description."),
			pID("space_id", "UUID or slug"),
			pStr("name", "Space name (2-100 chars)"),
			pStr("slug", "Space slug (2-100 chars)"),
			pStr("description", "Space description"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			name, _ := argOptString(args, "name")
			slug, _ := argOptString(args, "slug")
			description, _ := argOptString(args, "description")
			payload, err := client.RequestJSON(ctx, "/spaces/update", map[string]any{
				"spaceId":     id,
				"name":        nilIfEmptyStr(name),
				"slug":        nilIfEmptyStr(slug),
				"description": nilIfEmptyStr(description),
			})
			if err != nil {
				return nil, err
			}
			return spaceSummary(payload), nil
		})

	addTool(s, client, KindDestructive,
		mcp.NewTool("delete_space", desc("Delete a space and its pages. On Docmost v0.98.1+ this moves it to trash (restorable by workspace admins with restore_space); on older versions it is permanent."),
			pID("space_id", "UUID or slug"),
			mcp.WithBoolean("confirm", mcp.Required(), mcp.Description("Must be true")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			if b, ok := argBool(args, "confirm"); !ok || !b {
				return nil, apperrors.NewDocmostError("confirm must be true to delete a space")
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			if _, err := client.RequestJSON(ctx, "/spaces/delete", map[string]any{"spaceId": id}); err != nil {
				return nil, err
			}
			return util.Json{"spaceId": id, "deleted": true}, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("export_space", desc("Export a whole space as a zip of Markdown or HTML. Writes to output_path or a temp file."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("format", mcp.Description("Export format"), mcp.Enum("markdown", "html")),
			mcp.WithBoolean("include_attachments", mcp.Description("Include attachment files in the zip")),
			mcp.WithString("output_path", mcp.Description("Absolute output path inside the working or temp directory")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			format := "markdown"
			if f, ok := argOptString(args, "format"); ok {
				format = f
			}
			var includeAttachments any
			if b, ok := argBool(args, "include_attachments"); ok {
				includeAttachments = b
			}
			outPath := argString(args, "output_path")
			if outPath != "" {
				// Validate before any request, like the TS server.
				if _, err := safeExportPath(outPath); err != nil {
					return nil, err
				}
			}
			return exportZipWithTimeout(ctx, client, "/spaces/export", map[string]any{
				"spaceId":            id,
				"format":             format,
				"includeAttachments": includeAttachments,
			}, outPath, "space-"+id)
		})

	addTool(s, client, KindRead,
		mcp.NewTool("check_space_health", desc("Find likely wiki hygiene issues in a space: stale pages, empty/very short pages and duplicate titles. Metadata only by default; min_chars > 0 fetches each scanned page body. Bounded by max_pages."),
			pID("space_id", "UUID or slug"),
			pIntOpt("stale_days", "Flag pages untouched for more than this many days (default 180)"),
			pIntOpt("min_chars", "Flag pages whose body is shorter than this (needs body fetch; default 0 = off)"),
			pIntOpt("max_pages", "Max pages to scan (default 200)"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			staleDays := intOr(args, "stale_days", 180)
			minChars := intOr(args, "min_chars", 0)
			maxPages := intOr(args, "max_pages", 200)
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			var pages []any
			var nextCursor any
			moreAvailable := false
			for len(pages) < maxPages {
				result := util.AsItems(must(client.RequestJSON(ctx, "/pages/recent", map[string]any{
					"spaceId": id,
					"limit":   float64(min(maxPages-len(pages), 100)),
					"cursor":  nextCursor,
				})))
				pages = append(pages, result.Items...)
				meta := result.Meta
				if meta == nil {
					meta = util.Json{}
				}
				if c, ok := meta["nextCursor"].(string); ok && c != "" {
					nextCursor = c
				} else if c, ok := meta["cursor"].(string); ok && c != "" {
					nextCursor = c
				} else {
					nextCursor = nil
				}
				moreAvailable = meta["hasMore"] == true || nextCursor != nil
				if len(result.Items) == 0 || !moreAvailable {
					break
				}
			}
			if len(pages) > maxPages {
				pages = pages[:maxPages]
			}
			scanned := pages
			moreAvailable = moreAvailable || len(pages) >= maxPages
			now := time.Now()
			stale := []any{}
			byTitle := map[string][]any{}
			var order []string
			for _, item := range scanned {
				p, ok := item.(map[string]any)
				if !ok {
					continue
				}
				title := strings.ToLower(strings.TrimSpace(str(p, "title")))
				if title != "" {
					if _, seen := byTitle[title]; !seen {
						order = append(order, title)
					}
					byTitle[title] = append(byTitle[title], p)
				}
				if ts, ok := safetyParseTime(str(p, "updatedAt")); ok &&
					now.Sub(ts) > time.Duration(staleDays)*24*time.Hour {
					stale = append(stale, util.Pick(p, []string{"id", "slugId", "title", "updatedAt"}))
				}
			}

			// Body fetches go through a bounded pool instead of one RTT per page.
			short := []any{}
			if minChars > 0 {
				lengths := make([]int, len(scanned))
				done := make([]bool, len(scanned))
				err := util.Pooled(8, len(scanned), func(i int) error {
					p, ok := scanned[i].(map[string]any)
					if !ok {
						return nil
					}
					body, err := client.RequestJSON(context.WithoutCancel(ctx), "/pages/info", map[string]any{
						"pageId": p["id"], "format": "markdown",
					})
					if err != nil {
						return err
					}
					m, _ := body.(map[string]any)
					if m == nil {
						return nil
					}
					if text, ok := m["content"].(string); ok {
						lengths[i] = len([]rune(strings.TrimSpace(text)))
					}
					done[i] = true
					return nil
				})
				if err != nil {
					return nil, err
				}
				for i, item := range scanned {
					p, ok := item.(map[string]any)
					if !ok || !done[i] {
						continue
					}
					if lengths[i] < minChars {
						out := util.Pick(p, []string{"id", "slugId", "title"})
						out["chars"] = float64(lengths[i])
						short = append(short, out)
					}
				}
			}

			duplicates := []any{}
			for _, title := range order {
				group := byTitle[title]
				if len(group) <= 1 {
					continue
				}
				pagesOut := make([]any, 0, len(group))
				for _, p := range group {
					pagesOut = append(pagesOut, util.Pick(p, []string{"id", "slugId", "title"}))
				}
				duplicates = append(duplicates, util.Json{"title": title, "pages": pagesOut})
			}

			return util.Json{
				"spaceId":     id,
				"scanned":     float64(len(scanned)),
				"hasMore":     moreAvailable,
				"staleDays":   float64(staleDays),
				"minChars":    float64(minChars),
				"stale":       stale,
				"short":       short,
				"duplicates":  duplicates,
				"summary": util.Json{
					"staleCount":     float64(len(stale)),
					"shortCount":     float64(len(short)),
					"duplicateTitles": float64(len(duplicates)),
				},
			}, nil
		})
}

// ---- admin toolset (src/admin.ts, v0.98+ CE endpoints) ----

var spaceUUIDRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func registerAdminExtras(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindWrite,
		mcp.NewTool("archive_space", desc("Archive a space (hides it from the default list_spaces). Reversible with unarchive_space."),
			pID("space_id", "UUID or slug"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			if _, err := client.RequestJSON(ctx, "/spaces/archive", map[string]any{"spaceId": id}); err != nil {
				return nil, err
			}
			return util.Json{"spaceId": id, "archived": true}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("unarchive_space", desc("Restore an archived space."),
			pID("space_id", "UUID or slug"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			if _, err := client.RequestJSON(ctx, "/spaces/unarchive", map[string]any{"spaceId": id}); err != nil {
				return nil, err
			}
			return util.Json{"spaceId": id, "archived": false}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("restore_space", desc("Restore a space from trash (Docmost v0.98.1+). Requires workspace admin. Trashed spaces cannot be resolved by slug, so pass the space UUID."),
			pID("space_id", "Space UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			id := argString(args, "space_id")
			if !spaceUUIDRe.MatchString(id) {
				return nil, apperrors.NewDocmostError("Trashed spaces cannot be resolved by slug; pass the space UUID")
			}
			if _, err := client.RequestJSON(ctx, "/spaces/restore", map[string]any{"spaceId": id}); err != nil {
				return nil, err
			}
			return util.Json{"spaceId": id, "restored": true}, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("list_trashed_spaces", desc("List spaces in trash (Docmost v0.98.1+). Requires workspace admin."),
			pInt("limit"), pCursor(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			result := util.AsItems(must(client.RequestJSON(ctx, "/spaces/trash", map[string]any{
				"limit":  float64(intOr(args, "limit", 50)),
				"cursor": nilIfEmptyStr(argString(args, "cursor")),
			})))
			items := make([]any, 0, len(result.Items))
			for _, item := range result.Items {
				items = append(items, util.Pick(item, []string{"id", "name", "slug", "deletedAt", "permissions"}))
			}
			return util.Json{"items": items, "meta": result.Meta}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("set_space_homepage", desc("Set a space's home page. The page must be accessible to the current user."),
			pID("space_id", "UUID or slug"),
			pID("page_id", "Page UUID or slugId"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id", "page_id"); err != nil {
				return nil, err
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": argString(args, "page_id")})
			if err != nil {
				return nil, err
			}
			page, ok := payload.(map[string]any)
			if !ok {
				return nil, apperrors.NewDocmostError("Page not found: " + argString(args, "page_id"))
			}
			pageID, _ := page["id"].(string)
			if pageID == "" {
				return nil, apperrors.NewDocmostError("Page not found: " + argString(args, "page_id"))
			}
			if sid, ok := page["spaceId"].(string); ok && sid != "" && sid != spaceID {
				return nil, apperrors.NewDocmostError("The page belongs to a different space")
			}
			updated, err := client.RequestJSON(ctx, "/spaces/update", map[string]any{
				"spaceId": spaceID, "homePageId": pageID,
			})
			if err != nil {
				return nil, err
			}
			return util.Pick(updated, []string{"id", "name", "slug", "homePageId"}), nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_my_profile", desc("Get the current user's profile and preferences (locale, timezone, edit mode, notifications)."),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			me, err := client.RequestJSON(ctx, "/users/me", map[string]any{})
			if err != nil {
				return nil, err
			}
			target := me
			if m, ok := me.(map[string]any); ok {
				if user, ok := m["user"].(map[string]any); ok {
					target = user
				}
			}
			return util.Pick(target, []string{
				"id", "name", "email", "role", "avatarUrl", "locale", "timezone",
				"pageEditMode", "fullPageWidth", "editorToolbar", "settings",
			}), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("update_my_profile", desc("Update the current user's preferences. Only supplied fields change."),
			pStr("name", "Display name (1-100 chars)"),
			pStr("locale", "e.g. en, zh-CN"),
			pStr("timezone", "IANA timezone, e.g. Asia/Shanghai"),
			mcp.WithString("page_edit_mode", mcp.Description("Default editor mode"), mcp.Enum("read", "edit")),
			mcp.WithBoolean("full_page_width", mcp.Description("Use full page width")),
			mcp.WithBoolean("editor_toolbar", mcp.Description("Show the editor toolbar")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			body := util.Json{}
			if name, ok := argOptString(args, "name"); ok {
				body["name"] = name
			}
			if locale, ok := argOptString(args, "locale"); ok {
				body["locale"] = locale
			}
			if timezone, ok := argOptString(args, "timezone"); ok {
				body["timezone"] = timezone
			}
			if mode, ok := argOptString(args, "page_edit_mode"); ok {
				body["pageEditMode"] = mode
			}
			if b, ok := argBool(args, "full_page_width"); ok {
				body["fullPageWidth"] = b
			}
			if b, ok := argBool(args, "editor_toolbar"); ok {
				body["editorToolbar"] = b
			}
			if len(body) == 0 {
				return nil, apperrors.NewDocmostError("Provide at least one profile field to update")
			}
			updated, err := client.RequestJSON(ctx, "/users/update", body)
			if err != nil {
				return nil, err
			}
			return util.Pick(updated, []string{
				"id", "name", "email", "role", "locale", "timezone",
				"pageEditMode", "fullPageWidth", "editorToolbar",
			}), nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_my_recent_pages", desc("Pages recently visited/created by the current user."),
			pInt("limit"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			me, err := client.RequestJSON(ctx, "/users/me", map[string]any{})
			if err != nil {
				return nil, err
			}
			var userID any
			if m, ok := me.(map[string]any); ok {
				if user, ok := m["user"].(map[string]any); ok {
					userID = user["id"]
				} else {
					userID = m["id"]
				}
			}
			result := util.AsItems(must(client.RequestJSON(ctx, "/users/recent-pages", map[string]any{
				"userId": userID,
				"limit":  float64(intOr(args, "limit", 20)),
			})))
			items := make([]any, 0, len(result.Items))
			for _, item := range result.Items {
				items = append(items, util.Pick(item, []string{"id", "slugId", "title", "icon", "updatedAt"}))
			}
			return util.Json{"items": items, "meta": result.Meta}, nil
		})
}
