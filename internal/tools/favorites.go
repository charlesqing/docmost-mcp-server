package tools

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func pFavoriteType() mcp.ToolOption {
	return mcp.WithString("type", mcp.Required(), mcp.Description("page, space or template"),
		mcp.Enum("page", "space", "template"))
}

func favoriteBody(ctx context.Context, client *core.Client, args map[string]any) (string, util.Json, error) {
	id := argString(args, "id")
	typeName := argString(args, "type")
	if id == "" || typeName == "" {
		return "", nil, apperrors.NewDocmostError("missing required argument: type, id")
	}
	var resolved string
	var err error
	switch typeName {
	case "page":
		resolved, err = client.ResolvePageID(ctx, id)
	case "space":
		resolved, err = client.ResolveSpaceId(ctx, id)
	default:
		resolved = id
	}
	if err != nil {
		return "", nil, err
	}
	body := util.Json{"type": typeName}
	switch typeName {
	case "page":
		body["pageId"] = resolved
	case "space":
		body["spaceId"] = resolved
	default:
		body["templateId"] = resolved
	}
	return resolved, body, nil
}

func registerFavoriteTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("list_favorites", desc("List the ids of the authenticated user's favorites of a given type."),
			pFavoriteType(),
			pInt("limit"), pCursor(),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "type"); err != nil {
				return nil, err
			}
			body := map[string]any{"type": argString(args, "type")}
			if lim, ok := argInt(args, "limit"); ok {
				body["limit"] = float64(lim)
			}
			if cursor, ok := argOptString(args, "cursor"); ok {
				body["cursor"] = cursor
			}
			payload := must(client.RequestJSON(ctx, "/favorites/ids", body))
			return util.AsItems(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("add_favorite", desc("Add a page, space or template to the authenticated user's favorites."),
			pFavoriteType(),
			pID("id", "Page UUID or slugId, space UUID or slug, or template UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "type", "id"); err != nil {
				return nil, err
			}
			resolved, body, err := favoriteBody(ctx, client, args)
			if err != nil {
				return nil, err
			}
			if _, err := client.RequestJSON(ctx, "/favorites/add", body); err != nil {
				return nil, err
			}
			return util.Json{"type": body["type"], "id": resolved, "favorited": true}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("remove_favorite", desc("Remove a page, space or template from the authenticated user's favorites."),
			pFavoriteType(),
			pID("id", "Page UUID or slugId, space UUID or slug, or template UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "type", "id"); err != nil {
				return nil, err
			}
			resolved, body, err := favoriteBody(ctx, client, args)
			if err != nil {
				return nil, err
			}
			if _, err := client.RequestJSON(ctx, "/favorites/remove", body); err != nil {
				return nil, err
			}
			return util.Json{"type": body["type"], "id": resolved, "removed": true}, nil
		})
}
