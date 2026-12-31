package tools

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/docmost-mcp-server/internal/core"
	"github.com/charlesqing/docmost-mcp-server/internal/safety"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
)

func registerCommentTools(s *server.MCPServer, client *core.Client) {
	addTool(s, client, KindRead,
		mcp.NewTool("get_comments", desc("List page-level comments. Content is returned as Markdown. Each comment is re-fetched so edits are not stale."),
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
			result := util.AsItems(must(client.RequestJSON(ctx, "/comments", map[string]any{
				"pageId": pageID,
				"limit":  float64(intOr(args, "limit", 50)),
				"cursor": nilIfEmptyStr(argString(args, "cursor")),
			})))
			items := make([]any, 0, len(result.Items))
			for _, item := range result.Items {
				summary := hydrateComment(ctx, client, item)
				if client.Safety().UntrustedWrap {
					if text, ok := summary["content"].(string); ok {
						summary["content"] = safety.WrapUntrusted(text, "comment")
					}
				}
				items = append(items, summary)
			}
			return util.Json{"items": items, "meta": result.Meta}, nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("create_comment", desc("Add a page-level comment. Inline selection comments are not supported."),
			pID("page_id", "UUID or slugId"),
			pStrReq("markdown", "Comment body as Markdown"),
			mcp.WithString("parent_comment_id", mcp.Description("Reply to this comment")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "page_id", "markdown"); err != nil {
				return nil, err
			}
			pageID, _, err := resolvePage(ctx, client, args["page_id"])
			if err != nil {
				return nil, err
			}
			var parentID any
			if s, ok := argOptString(args, "parent_comment_id"); ok {
				parentID = s
			}
			payload, err := client.RequestJSON(ctx, "/comments/create", map[string]any{
				"pageId":          pageID,
				"content":         client.CommentContent(argString(args, "markdown")),
				"type":            "page",
				"parentCommentId": parentID,
			})
			if err != nil {
				return nil, err
			}
			return commentSummary(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("update_comment", desc("Replace a comment body. You can update your own comments."),
			pID("comment_id", "Comment UUID"),
			pStrReq("markdown", "Comment body as Markdown"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "comment_id", "markdown"); err != nil {
				return nil, err
			}
			payload, err := client.RequestJSON(ctx, "/comments/update", map[string]any{
				"commentId": argString(args, "comment_id"),
				"content":   client.CommentContent(argString(args, "markdown")),
			})
			if err != nil {
				return nil, err
			}
			return commentSummary(payload), nil
		})

	addTool(s, client, KindWrite,
		mcp.NewTool("resolve_comment", desc("Resolve or reopen a page comment."),
			pID("comment_id", "Comment UUID"),
			mcp.WithBoolean("resolved", mcp.Required(), mcp.Description("True to resolve, false to reopen")),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "comment_id", "resolved"); err != nil {
				return nil, err
			}
			resolved, _ := argBool(args, "resolved")
			return client.RequestJSON(ctx, "/comments/resolve", map[string]any{
				"commentId": argString(args, "comment_id"),
				"resolved":  resolved,
			})
		})

	addTool(s, client, KindDestructive,
		mcp.NewTool("delete_comment", desc("Delete a comment. Owners can delete their own; space admins can delete any comment."),
			pID("comment_id", "Comment UUID"),
		),
		func(ctx context.Context, client *core.Client, args map[string]any) (any, error) {
			if err := mustArg(args, "comment_id"); err != nil {
				return nil, err
			}
			id := argString(args, "comment_id")
			if _, err := client.RequestJSON(ctx, "/comments/delete", map[string]any{"commentId": id}); err != nil {
				return nil, err
			}
			return util.Json{"commentId": id, "deleted": true}, nil
		})
}
