package tools

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func registerSearchTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("search_attachments", desc("Search attachments by name or text. Enterprise only: Community gets 403. Prefer get_attachment_info when you have an id."),
			pStrReq("query", "Search text"),
			pStr("space_id", "UUID or slug"),
			pInt("limit"),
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
			body := map[string]any{"query": argString(args, "query"), "spaceId": spaceID}
			if lim, ok := argInt(args, "limit"); ok {
				body["limit"] = float64(lim)
			}
			payload, err := client.RequestJSON(ctx, "/search-attachments", body)
			if err != nil {
				return nil, attachmentSearchError(err)
			}
			return util.AsItems(payload), nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("search_suggest", desc("Typeahead suggestions. Pages are included by default (set include_pages=false to skip). Users and groups default to off."),
			pStrReq("query", "Search text"),
			pStr("space_id", "UUID or slug"),
			mcp.WithBoolean("include_users", mcp.Description("Include users. Default false")),
			mcp.WithBoolean("include_groups", mcp.Description("Include groups. Default false")),
			mcp.WithBoolean("include_pages", mcp.Description("Include page titles. Default true")),
			pInt("limit"), pVerbose(),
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
			includeUsers := boolArg(args, "include_users")
			includeGroups := boolArg(args, "include_groups")
			includePages := true
			if b, ok := argBool(args, "include_pages"); ok {
				includePages = b
			}
			body := map[string]any{
				"query":         argString(args, "query"),
				"spaceId":       spaceID,
				"includeUsers":  includeUsers,
				"includeGroups": includeGroups,
				"includePages":  includePages,
			}
			if lim, ok := argInt(args, "limit"); ok {
				body["limit"] = float64(lim)
			}
			found, err := client.RequestJSON(ctx, "/search/suggest", body)
			if err != nil {
				return nil, err
			}
			verbose := boolArg(args, "verbose")
			if verbose {
				return found, nil
			}
			record, ok := found.(map[string]any)
			if !ok {
				return found, nil
			}
			if pages, ok := record["pages"].([]any); ok {
				out := util.Json{}
				for k, v := range record {
					out[k] = v
				}
				trimmed := make([]any, 0, len(pages))
				for _, page := range pages {
					trimmed = append(trimmed, util.Omit(page, []string{"spaceId"}))
				}
				out["pages"] = trimmed
				return out, nil
			}
			return found, nil
		})
}

func registerWorkspaceTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("get_current_user", desc("Get the authenticated user and workspace context, detected Docmost version, and whether this session is read-only."),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			me, err := client.RequestJSON(ctx, "/users/me", map[string]any{})
			if err != nil {
				return nil, err
			}
			probe := client.SessionInfo(ctx)
			verbose := boolArg(args, "verbose")
			if verbose {
				record, ok := me.(map[string]any)
				if !ok {
					return util.Json{"me": me, "probe": probe}, nil
				}
				out := util.Json{}
				for k, v := range record {
					out[k] = v
				}
				for k, v := range probe {
					out[k] = v
				}
				return out, nil
			}
			user, workspace := util.Json{}, util.Json{}
			if record, ok := me.(map[string]any); ok {
				if u, ok := record["user"].(map[string]any); ok {
					user = util.Pick(u, []string{"id", "name", "email", "role", "workspaceId"})
				}
				if w, ok := record["workspace"].(map[string]any); ok {
					workspace = util.Pick(w, []string{"id", "name", "defaultSpaceId", "memberCount"})
				}
			}
			out := util.Json{"user": user, "workspace": workspace}
			for k, v := range probe {
				out[k] = v
			}
			return out, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_workspace_info", desc("Get workspace details and the plan's enabled features (entitlements)."),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			info, err := client.RequestJSON(ctx, "/workspace/info", map[string]any{})
			if err != nil {
				return nil, err
			}
			entitlements, err := client.RequestJSON(ctx, "/workspace/entitlements", map[string]any{})
			if err != nil {
				return nil, err
			}
			if boolArg(args, "verbose") {
				record, ok := info.(map[string]any)
				if !ok {
					return util.Json{"workspace": info, "entitlements": entitlements}, nil
				}
				out := util.Json{}
				for k, v := range record {
					out[k] = v
				}
				out["entitlements"] = entitlements
				return out, nil
			}
			return util.Json{
				"workspace":    util.Pick(info, []string{
					"id", "name", "description", "hostname", "customDomain",
					"defaultRole", "defaultSpaceId", "memberCount",
				}),
				"entitlements": entitlements,
			}, nil
		})

	addTool(s, client, KindRead,
		mcp.NewTool("list_workspace_members", desc("List workspace members."),
			pInt("limit"), pCursor(),
			pStr("query", "Optional member search text"),
			pVerbose(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			payload := must(client.RequestJSON(ctx, "/workspace/members", map[string]any{
				"limit":  float64(intOr(args, "limit", 50)),
				"cursor": nilIfEmptyStr(argString(args, "cursor")),
				"query":  nilIfEmptyStr(argString(args, "query")),
			}))
			return slimItems(payload, func(m any) util.Json {
				return util.Pick(m, []string{"id", "name", "email", "role"})
			}, args), nil
		})
}
