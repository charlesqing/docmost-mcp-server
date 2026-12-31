package tools

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func registerAttachmentTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindWrite,
		mcp.NewTool("upload_attachment", desc("Upload a local file to a page. Returns attachment metadata including the /api/files/:id/:name URL path."),
			pID("page_id", "UUID or slugId"),
			pStrReq("file_path", "Absolute local path"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id", "file_path"); err != nil {
				return nil, err
			}
			pageID, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			return client.UploadFile(ctx, pageID, argString(args, "file_path"))
		})

	addTool(s, client, KindRead,
		mcp.NewTool("get_attachment_info", desc("Get metadata for an uploaded attachment."),
			pID("attachment_id", "Attachment UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "attachment_id"); err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/files/info", map[string]any{
				"attachmentId": argString(args, "attachment_id"),
			})
		})
}

func registerLabelTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("list_page_labels", desc("List labels on a page."),
			pID("page_id", "UUID or slugId"),
			pInt("limit"), pCursor(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id"); err != nil {
				return nil, err
			}
			pageID, _, err := resolvePage(ctx, client, args["page_id"])
			if err != nil {
				return nil, err
			}
			payload := must(client.RequestJSON(ctx, "/pages/labels", map[string]any{
				"pageId": pageID,
				"limit":  float64(intOr(args, "limit", 50)),
				"cursor": nilIfEmptyStr(argString(args, "cursor")),
			}))
			return util.AsItems(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("add_page_labels", desc("Add one or more labels to a page. Names are normalized to lowercase kebab-case."),
			pID("page_id", "UUID or slugId"),
			mcp.WithArray("names", mcp.Required(), mcp.Description("Label names (1-25)"),
				mcp.Items(map[string]any{"type": "string", "minLength": 1})),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id", "names"); err != nil {
				return nil, err
			}
			names := argStringList(args, "names")
			if len(names) == 0 {
				return nil, apperrors.NewDocmostError("names must contain at least one label")
			}
			normalized := make([]string, 0, len(names))
			for _, name := range names {
				if n := util.NormalizeLabel(name); n != "" {
					normalized = append(normalized, n)
				}
			}
			pageID, _, err := resolvePage(ctx, client, args["page_id"])
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/pages/labels/add", map[string]any{
				"pageId": pageID,
				"names":  normalized,
			})
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("remove_page_label", desc("Remove a label from a page by label ID."),
			pID("page_id", "UUID or slugId"),
			pID("label_id", "Label UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id", "label_id"); err != nil {
				return nil, err
			}
			pageID, err := client.ResolvePageID(ctx, argString(args, "page_id"))
			if err != nil {
				return nil, err
			}
			labelID := argString(args, "label_id")
			if _, err := client.RequestJSON(ctx, "/pages/labels/remove", map[string]any{
				"pageId":  pageID,
				"labelId": labelID,
			}); err != nil {
				return nil, err
			}
			return util.Json{"pageId": pageID, "labelId": labelID, "removed": true}, nil
		})
}

func registerMemberTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("list_space_members", desc("List members and groups in a space."),
			pID("space_id", "UUID or slug"),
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
			payload := must(client.RequestJSON(ctx, "/spaces/members", map[string]any{
				"spaceId": spaceID,
				"limit":   float64(intOr(args, "limit", 50)),
				"cursor":  nilIfEmptyStr(argString(args, "cursor")),
			}))
			return slimItems(payload, func(m any) util.Json {
				return util.Omit(m, []string{"avatarUrl", "createdAt"})
			}, args), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("add_space_members", desc("Add users and/or groups to a space with a role."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("role", mcp.Required(), mcp.Description("Member role"), mcp.Enum("admin", "writer", "reader")),
			mcp.WithArray("user_ids", mcp.Description("User UUIDs"), mcp.Items(map[string]any{"type": "string"})),
			mcp.WithArray("group_ids", mcp.Description("Group UUIDs"), mcp.Items(map[string]any{"type": "string"})),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id", "role"); err != nil {
				return nil, err
			}
			userIDs := argStringList(args, "user_ids")
			groupIDs := argStringList(args, "group_ids")
			if len(userIDs) == 0 && len(groupIDs) == 0 {
				return nil, apperrors.NewDocmostError("Provide user_ids or group_ids")
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			return client.RequestJSON(ctx, "/spaces/members/add", map[string]any{
				"spaceId":  spaceID,
				"role":     argString(args, "role"),
				"userIds":  toAnySlice(userIDs),
				"groupIds": toAnySlice(groupIDs),
			})
		})

	addTool(s, client, KindDestructive,
		mcp.NewTool("remove_space_member", desc("Remove a user or group from a space."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("user_id", mcp.Description("User UUID")),
			mcp.WithString("group_id", mcp.Description("Group UUID")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id"); err != nil {
				return nil, err
			}
			userID, hasUser := argOptString(args, "user_id")
			groupID, hasGroup := argOptString(args, "group_id")
			if hasUser == hasGroup {
				return nil, apperrors.NewDocmostError("Provide exactly one of user_id or group_id")
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			body := map[string]any{"spaceId": spaceID}
			if hasUser {
				body["userId"] = userID
			} else {
				body["groupId"] = groupID
			}
			if _, err := client.RequestJSON(ctx, "/spaces/members/remove", body); err != nil {
				return nil, err
			}
			return util.Json{"removed": true}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("update_space_member_role", desc("Change a space member or group's role."),
			pID("space_id", "UUID or slug"),
			mcp.WithString("role", mcp.Required(), mcp.Description("Member role"), mcp.Enum("admin", "writer", "reader")),
			mcp.WithString("user_id", mcp.Description("User UUID")),
			mcp.WithString("group_id", mcp.Description("Group UUID")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "space_id", "role"); err != nil {
				return nil, err
			}
			userID, hasUser := argOptString(args, "user_id")
			groupID, hasGroup := argOptString(args, "group_id")
			if hasUser == hasGroup {
				return nil, apperrors.NewDocmostError("Provide exactly one of user_id or group_id")
			}
			spaceID, err := client.ResolveSpaceId(ctx, argString(args, "space_id"))
			if err != nil {
				return nil, err
			}
			body := map[string]any{"spaceId": spaceID, "role": argString(args, "role")}
			if hasUser {
				body["userId"] = userID
			} else {
				body["groupId"] = groupID
			}
			return client.RequestJSON(ctx, "/spaces/members/change-role", body)
		})
}

func toAnySlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}
