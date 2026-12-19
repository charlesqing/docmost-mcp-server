import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import type { DocmostClient } from "./client.js";
import { DocmostError } from "./errors.js";
import { asItems, errorResult, pick, textResult, type Json } from "./util.js";

type ToolKind = "read" | "write" | "destructive";
const hints = (kind: ToolKind) =>
  kind === "read" ? { readOnlyHint: true } : { destructiveHint: kind === "destructive" };

/**
 * v0.98+ CE tools that operate on workspace/space settings and the current user's
 * profile. Endpoint contracts verified against live docmost:0.98.0 and v0.98.1
 * instances (space trash endpoints are v0.98.1+).
 */
export function registerAdminTools(server: McpServer, client: DocmostClient): void {
  const wrap = (kind: ToolKind, fn: (args: Record<string, unknown>) => Promise<unknown>) =>
    async (args: Record<string, unknown>) => {
      try {
        if (kind !== "read") client.assertMutable();
        return textResult(await fn(args));
      } catch (error) {
        return errorResult(error);
      }
    };

  server.registerTool(
    "archive_space",
    {
      description: "Archive a space (hides it from the default list_spaces). Reversible with unarchive_space.",
      annotations: hints("write"),
      inputSchema: { space_id: z.string().min(1).describe("UUID or slug") },
    },
    wrap("write", async (args) => {
      const id = await client.resolveSpaceId(String(args.space_id));
      await client.request("/spaces/archive", { spaceId: id });
      return { spaceId: id, archived: true };
    }),
  );

  server.registerTool(
    "unarchive_space",
    {
      description: "Restore an archived space.",
      annotations: hints("write"),
      inputSchema: { space_id: z.string().min(1).describe("UUID or slug") },
    },
    wrap("write", async (args) => {
      const id = await client.resolveSpaceId(String(args.space_id));
      await client.request("/spaces/unarchive", { spaceId: id });
      return { spaceId: id, archived: false };
    }),
  );

  server.registerTool(
    "restore_space",
    {
      description: "Restore a space from trash (Docmost v0.98.1+). Requires workspace admin. Trashed spaces cannot be resolved by slug, so pass the space UUID.",
      annotations: hints("write"),
      inputSchema: { space_id: z.string().min(1).describe("Space UUID") },
    },
    wrap("write", async (args) => {
      const id = String(args.space_id);
      if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id)) {
        throw new DocmostError("Trashed spaces cannot be resolved by slug; pass the space UUID");
      }
      await client.request("/spaces/restore", { spaceId: id });
      return { spaceId: id, restored: true };
    }),
  );

  server.registerTool(
    "list_trashed_spaces",
    {
      description: "List spaces in trash (Docmost v0.98.1+). Requires workspace admin.",
      annotations: hints("read"),
      inputSchema: {
        limit: z.number().int().min(1).max(100).optional(),
        cursor: z.string().optional().describe("meta.nextCursor"),
      },
    },
    wrap("read", async (args) => {
      const result = asItems(
        await client.request("/spaces/trash", {
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      );
      return {
        items: result.items.map((item) => pick(item, ["id", "name", "slug", "deletedAt", "permissions"])),
        meta: result.meta,
      };
    }),
  );

  server.registerTool(
    "set_space_homepage",
    {
      description: "Set a space's home page. The page must be accessible to the current user.",
      annotations: hints("write"),
      inputSchema: {
        space_id: z.string().min(1).describe("UUID or slug"),
        page_id: z.string().min(1).describe("Page UUID or slugId"),
      },
    },
    wrap("write", async (args) => {
      const spaceId = await client.resolveSpaceId(String(args.space_id));
      const page = (await client.request("/pages/info", { pageId: args.page_id })) as Json;
      if (typeof page.id !== "string") {
        throw new Error(`Page not found: ${String(args.page_id)}`);
      }
      if (typeof page.spaceId === "string" && page.spaceId !== spaceId) {
        throw new Error("The page belongs to a different space");
      }
      const updated = (await client.request("/spaces/update", {
        spaceId,
        homePageId: page.id,
      })) as Json;
      return pick(updated, ["id", "name", "slug", "homePageId"]);
    }),
  );

  server.registerTool(
    "get_my_profile",
    {
      description: "Get the current user's profile and preferences (locale, timezone, edit mode, notifications).",
      annotations: hints("read"),
      inputSchema: {},
    },
    wrap("read", async () => {
      const me = (await client.request("/users/me", {})) as Json;
      return pick(me.user as Json ?? me, [
        "id", "name", "email", "role", "avatarUrl", "locale", "timezone",
        "pageEditMode", "fullPageWidth", "editorToolbar", "settings",
      ]);
    }),
  );

  server.registerTool(
    "update_my_profile",
    {
      description: "Update the current user's preferences. Only supplied fields change.",
      annotations: hints("write"),
      inputSchema: {
        name: z.string().min(1).max(100).optional(),
        locale: z.string().min(2).max(20).optional().describe("e.g. en, zh-CN"),
        timezone: z.string().min(1).optional().describe("IANA timezone, e.g. Asia/Shanghai"),
        page_edit_mode: z.enum(["read", "edit"]).optional(),
        full_page_width: z.boolean().optional(),
        editor_toolbar: z.boolean().optional(),
      },
    },
    wrap("write", async (args) => {
      const body: Json = {};
      if (args.name) body.name = args.name;
      if (args.locale) body.locale = args.locale;
      if (args.timezone) body.timezone = args.timezone;
      if (args.page_edit_mode) body.pageEditMode = args.page_edit_mode;
      if (args.full_page_width !== undefined) body.fullPageWidth = args.full_page_width;
      if (args.editor_toolbar !== undefined) body.editorToolbar = args.editor_toolbar;
      if (Object.keys(body).length === 0) {
        throw new Error("Provide at least one profile field to update");
      }
      const updated = (await client.request("/users/update", body)) as Json;
      return pick(updated, [
        "id", "name", "email", "role", "locale", "timezone",
        "pageEditMode", "fullPageWidth", "editorToolbar",
      ]);
    }),
  );

  server.registerTool(
    "get_my_recent_pages",
    {
      description: "Pages recently visited/created by the current user.",
      annotations: hints("read"),
      inputSchema: { limit: z.number().int().min(1).max(100).optional() },
    },
    wrap("read", async (args) => {
      const me = (await client.request("/users/me", {})) as Json;
      const userId = (me.user as Json | undefined)?.id ?? me.id;
      const result = asItems(
        await client.request("/users/recent-pages", {
          userId,
          limit: args.limit ?? 20,
        }),
      );
      return {
        items: result.items.map((p) => pick(p, ["id", "slugId", "title", "icon", "updatedAt"])),
        meta: result.meta,
      };
    }),
  );
}
