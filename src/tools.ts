import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import type { DocmostClient } from "./client.js";
import { TOOLSET_NAMES, type ToolsetName } from "./config.js";
import { DocmostError, VersionError } from "./errors.js";
import { busyPageError, isPageBusy, sanitizeLabel, wrapUntrusted } from "./safety.js";
import { registerAdminTools } from "./admin.js";
import {
  asItems,
  errorResult,
  exportFileName,
  findSection,
  MAX_CONTENT_CHARS,
  normalizeLabel,
  omit,
  outline,
  pageAck,
  pageSummary,
  pick,
  proseMirrorToMarkdown,
  sectionToMarkdown,
  slugify,
  slimPage,
  sliceContent,
  textResult,
  type Json,
  type PageEdit,
} from "./util.js";
import { mkdir, writeFile, realpath } from "node:fs/promises";
import { dirname, isAbsolute, join, resolve, sep } from "node:path";
import { tmpdir } from "node:os";

// Exports can pull a whole space, so they get a wider window than ordinary API calls.
const LONG_REQUEST_TIMEOUT_MS = 120_000;

const pageId = z.string().min(1).describe("UUID or slugId");
const spaceId = z.string().min(1).describe("UUID or slug");
const limit = z.number().int().min(1).max(100).optional();
const cursor = z.string().optional().describe("meta.nextCursor");
const verbose = z.boolean().optional().describe("Full metadata");

const copied = (page: unknown, args: Record<string, unknown>) =>
  args.verbose ? page : { ...pageAck(page), ...pick(page, ["parentPageId", "childPageIds"]) };

const ack = (page: unknown, args: Record<string, unknown>) => (args.verbose ? pageSummary(page) : pageAck(page));

// The shared space is shown once per list; verbose keeps the full per-item metadata.
function pageList(items: unknown[], meta: unknown, args: Record<string, unknown>): Json {
  if (args.verbose) {
    return { items: items.map(pageSummary), meta };
  }
  const space = (items[0] as Json | undefined)?.space;
  return { ...(space ? { space } : {}), items: items.map(slimPage), meta };
}

type ToolKind = "read" | "write" | "destructive";

// MCP defaults are readOnlyHint=false, destructiveHint=true, openWorldHint=true, so only what differs is sent.
function hints(kind: ToolKind) {
  return kind === "read" ? { readOnlyHint: true } : { destructiveHint: kind === "destructive" };
}

function wrap(
  client: DocmostClient,
  kind: ToolKind,
  fn: (args: Record<string, unknown>) => Promise<unknown>,
) {
  return async (args: Record<string, unknown>) => {
    try {
      if (kind !== "read") {
        client.assertMutable();
      }
      return textResult(await fn(args));
    } catch (error) {
      return errorResult(error);
    }
  };
}

async function resolvePage(client: DocmostClient, value: unknown): Promise<string | undefined> {
  return value ? client.resolvePageId(String(value)) : undefined;
}

// Slim every item of a list payload; verbose returns the server payload as before.
function slimItems(payload: unknown, slim: (item: unknown) => Json, args: Record<string, unknown>): unknown {
  const result = asItems(payload);
  return args.verbose ? result : { items: result.items.map(slim), meta: result.meta };
}

const TOOLSETS: Record<ToolsetName, (server: McpServer, client: DocmostClient) => void> = {
  pages: registerPageTools,
  spaces: registerSpaceTools,
  comments: registerCommentTools,
  search: registerSearchTools,
  workspace: registerWorkspaceTools,
  attachments: registerAttachmentTools,
  labels: registerLabelTools,
  members: registerMemberTools,
  favorites: registerFavoriteTools,
  admin: registerAdminTools,
};

// Registered in a fixed order whatever order the caller lists them, so the tool list stays stable.
export function registerTools(
  server: McpServer,
  client: DocmostClient,
  toolsets: readonly ToolsetName[] = TOOLSET_NAMES,
): void {
  for (const name of TOOLSET_NAMES) {
    if (toolsets.includes(name)) {
      TOOLSETS[name](server, client);
    }
  }
}

function registerPageTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "search_pages",
    {
      description: "Full-text search for pages the authenticated user can access. Optionally scope to a space. Note: Docmost v0.98.1 bounds offset to 200.",
      annotations: hints("read"),
      inputSchema: {
        query: z.string().min(1).describe("Search text"),
        space_id: spaceId.optional(),
        limit,
        offset: z.number().int().min(0).max(200).optional().describe("Result offset (max 200 on Docmost v0.98.1+)"),
        verified_only: z.boolean().optional().describe("Only verified pages (Docmost v0.98.1+)"),
        verbose,
      },
    },
    wrap(client, "read", async (args) => {
      const spaceIdValue = args.space_id
        ? await client.resolveSpaceId(String(args.space_id))
        : undefined;
      let result;
      try {
        result = asItems(
          await client.request("/search", {
            query: args.query,
            spaceId: spaceIdValue,
            limit: args.limit,
            offset: args.offset,
            ...(args.verified_only !== undefined ? { verifiedOnly: args.verified_only } : {}),
          }),
        );
      } catch (error) {
        const status = error instanceof DocmostError ? error.status : undefined;
        const message = error instanceof Error ? error.message : String(error);
        if (args.verified_only === true && (status === 403 || /requires a valid license/i.test(message))) {
          throw new DocmostError(
            "verified_only requires a Docmost Enterprise license. Community Edition rejects verifiedOnly with HTTP 403. Omit it or set verified_only: false.",
            403,
          );
        }
        throw error;
      }
      return {
        items: result.items.map((item) => {
          const page = item as Json;
          return {
            id: page.id,
            slugId: page.slugId,
            title: page.title,
            icon: page.icon,
            // Slim: a scoped search shares one space, so only an unscoped search names each item's space.
            ...(args.verbose ? { spaceId: page.spaceId } : {}),
            highlight:
              client.safety.untrustedWrap && typeof page.highlight === "string"
                ? wrapUntrusted(page.highlight, "search snippet")
                : page.highlight,
            rank: page.rank,
            ...(args.verbose || !args.space_id ? { space: page.space } : {}),
          };
        }),
        meta: result.meta,
      };
    }),
  );

  server.registerTool(
    "get_page",
    {
      description:
        "Get page metadata and Markdown body (format=json for ProseMirror). To read less: outline=true lists headings, heading returns one section, max_chars+offset page the body (follow next_offset).",
      annotations: hints("read"),
      inputSchema: {
        page_id: pageId,
        format: z.enum(["markdown", "html", "json"]).optional().describe("Default markdown"),
        outline: z.boolean().optional().describe("Headings only"),
        heading: z.string().optional().describe("One section as Markdown. Text, or '## Text' to pin the level"),
        max_chars: z.number().int().min(1).optional().describe("Max characters to return"),
        offset: z.number().int().min(0).optional().describe("Start position"),
      },
    },
    wrap(client, "read", async (args) => {
      const wantsDoc = Boolean(args.outline || args.heading);
      if (args.outline && args.heading) {
        throw new DocmostError("Use either outline or heading, not both");
      }
      const format = wantsDoc ? "json" : ((args.format as string | undefined) ?? "markdown");
      const page = (await client.request("/pages/info", {
        pageId: args.page_id,
        format,
      })) as Json;
      let content = page.content;
      // Markdown hides tables/callouts/mentions etc. Read the JSON in parallel to warn agents.
      let markdownLosses: string[] = [];
      if (client.safety.detectMarkdownLoss && format === "markdown" && !wantsDoc) {
        try {
          // The probe doubles the transfer for every read, so the client memoizes
          // per page revision ("<pageId>|<updatedAt>").
          markdownLosses = await client.markdownLosses(String(page.id), page.updatedAt, () =>
            client.request("/pages/info", { pageId: args.page_id, format: "json" }) as Promise<Json>,
          );
        } catch {
          // A failed loss probe must never fail the read itself.
        }
      }
      if (wantsDoc) {
        const doc = (typeof content === "string" ? JSON.parse(content) : content) as Json;
        if (args.outline) {
          return { ...pageSummary(page), outline: outline(doc) };
        }
        content = sectionToMarkdown(doc, findSection(doc, String(args.heading)));
      }
      let paging: Json = {};
      const paged = args.max_chars !== undefined || args.offset !== undefined;
      if (paged && typeof content !== "string") {
        throw new DocmostError("max_chars and offset need format markdown or html");
      }
      // shortcut: format=json bodies are not capped (objects cannot be sliced); upgrade if agents hit huge JSON pages.
      if (typeof content === "string" && (paged || content.length > MAX_CONTENT_CHARS)) {
        ({ content, ...paging } = sliceContent(content, args.offset as number | undefined, args.max_chars as number | undefined));
      }
      // Sections returned via heading are page content too (untrusted text), so they get the
      // same envelope as full bodies. outline returns an object with no body text and is exempt.
      const safeContent =
        client.safety.untrustedWrap && typeof content === "string"
          ? wrapUntrusted(content, sanitizeLabel(page.title) || String(page.slugId ?? "page"))
          : content;
      return {
        ...pageSummary(page),
        content: safeContent,
        ...(markdownLosses.length > 0 ? { markdown_loses: markdownLosses } : {}),
        creator: page.creator,
        lastUpdatedBy: page.lastUpdatedBy,
        ...paging,
      };
    }),
  );

  server.registerTool(
    "create_page",
    {
      description: "Create a page in a space from Markdown, optionally under a parent.",
      annotations: hints("write"),
      inputSchema: {
        space_id: spaceId,
        title: z.string().min(1).describe("Page title"),
        markdown: z.string().optional().describe("Page body as Markdown"),
        parent_page_id: z.string().optional().describe("Parent UUID or slugId"),
        icon: z.string().optional().describe("Page icon, usually an emoji"),
        verbose,
      },
    },
    wrap(client, "write", async (args) => {
      await client.assertWritable();
      const resolvedSpaceId = await client.resolveSpaceId(String(args.space_id));
      const markdown = args.markdown as string | undefined;
      const created = (await client.request("/pages/create", {
        spaceId: resolvedSpaceId,
        title: args.title,
        parentPageId: await resolvePage(client, args.parent_page_id),
        icon: args.icon,
        ...(markdown
          ? { content: markdown, format: "markdown" }
          : {}),
      })) as Json;

      if (markdown) {
        try {
          await client.confirmMarkdownWrite(created, markdown);
        } catch (error) {
          if (!(error instanceof VersionError) || typeof created.id !== "string") {
            throw error;
          }
          const updated = await client.request("/pages/update", {
            pageId: created.id,
            title: args.title,
            content: markdown,
            format: "markdown",
            operation: "replace",
          });
          await client.confirmMarkdownWrite(updated, markdown);
          return ack(updated, args);
        }
      }
      return ack(created, args);
    }),
  );

  server.registerTool(
    "update_page",
    {
      description: "Update a page title, icon, and/or Markdown body (operation: replace default, append, prepend). For partial edits use edit_page. dry_run previews the change without writing.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        title: z.string().optional(),
        icon: z.string().optional(),
        markdown: z.string().optional().describe("New Markdown body"),
        operation: z
          .enum(["replace", "append", "prepend"])
          .optional()
          .describe("How to apply markdown. Default replace"),
        dry_run: z.boolean().optional().describe("Preview only; do not write"),
        verbose,
      },
    },
    wrap(client, "write", async (args) => {
      const operation = (args.operation as "replace" | "append" | "prepend" | undefined) ?? "replace";
      let current: Record<string, unknown> | undefined;
      if (args.markdown) {
        await client.assertWritable();
        current = (await client.request("/pages/info", { pageId: args.page_id })) as Record<string, unknown>;
        client.assertPageEditable(current, String(args.page_id));
        if (operation === "replace" && client.safety.busyWindowMs > 0) {
          const editor = await client.getCurrentUserId();
          if (isPageBusy(current, editor, Date.now(), client.safety.busyWindowMs)) {
            throw busyPageError(String(args.page_id), client.safety.busyWindowMs, current.updatedAt);
          }
        }
      }
      if (args.dry_run) {
        return {
          page_id: args.page_id,
          dry_run: true,
          operation,
          title: args.title,
          icon: args.icon,
          markdown: args.markdown,
          note: "Preview only. Nothing was written; drop dry_run to apply.",
        };
      }
      const updated = await client.request("/pages/update", {
        pageId: args.page_id,
        title: args.title,
        icon: args.icon,
        ...(args.markdown
          ? {
              content: args.markdown,
              format: "markdown",
              operation,
            }
          : {}),
      });
      if (args.markdown) {
        await client.confirmMarkdownWrite(updated, String(args.markdown));
        await client.verifyBodyWrite(String(args.page_id), operation, String(args.markdown));
      }
      return ack(updated, args);
    }),
  );

  server.registerTool(
    "edit_page",
    {
      description:
        "Edit parts of a page, leaving the rest as is. edits run in order, written once; if any fails nothing is written. Modes: replace_text (old_text must match once in one paragraph, or use replace_all), replace_section (keeps the heading, replaces what is under it), insert_after_section (after its subsections), insert_in_section (at=start, or at=end, the default: end of its own body before any subsection), delete_section. heading is the text, or '## Text' to pin the level.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        edits: z
          .array(
            z.object({
              mode: z.enum(["replace_text", "replace_section", "insert_after_section", "insert_in_section", "delete_section"]),
              at: z.enum(["start", "end"]).optional(),
              old_text: z.string().optional(),
              new_text: z.string().optional(),
              replace_all: z.boolean().optional(),
              heading: z.string().optional(),
              markdown: z.string().optional().describe("Headings, paragraphs, one-level lists, code, bold/italic/code/links only"),
            }),
          )
          .min(1)
          .max(50),
        expected_updated_at: z
          .string()
          .optional()
          .describe("updatedAt from get_page; refused if the page changed since"),
        dry_run: z.boolean().optional().describe("Preview the resulting Markdown without writing"),
      },
    },
    wrap(client, "write", async (args) =>
      args.dry_run
        ? client.dryRunEdit(String(args.page_id), args.edits as PageEdit[])
        : client.editPage(String(args.page_id), args.edits as PageEdit[], args.expected_updated_at as string | undefined),
    ),
  );

  server.registerTool(
    "list_pages",
    {
      description:
        "List pages in a space. view=recent (default) is recently updated pages, not the sidebar tree; view=tree is space-root pages in sidebar order. Use list_child_pages for children.",
      annotations: hints("read"),
      inputSchema: {
        space_id: spaceId,
        view: z
          .enum(["recent", "tree"])
          .optional()
          .describe("recent (default) or tree for sidebar-root pages"),
        limit,
        cursor,
        verbose,
      },
    },
    wrap(client, "read", async (args) => {
      const resolvedSpaceId = await client.resolveSpaceId(String(args.space_id));
      const view = (args.view as string | undefined) ?? "recent";
      const result = asItems(
        await client.request(view === "tree" ? "/pages/sidebar-pages" : "/pages/recent", {
          spaceId: resolvedSpaceId,
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      );
      return { view, ...pageList(result.items, result.meta, args) };
    }),
  );

  server.registerTool(
    "list_child_pages",
    {
      description: "List direct child pages of a page, in sidebar order. Omit page_id and pass space_id for space-root pages.",
      annotations: hints("read"),
      inputSchema: {
        page_id: pageId.optional(),
        space_id: spaceId.optional(),
        limit,
        cursor,
        verbose,
      },
    },
    wrap(client, "read", async (args) => {
      if (!args.page_id && !args.space_id) {
        throw new Error("Provide page_id or space_id");
      }
      const result = asItems(
        await client.request("/pages/sidebar-pages", {
          pageId: await resolvePage(client, args.page_id),
          spaceId: args.space_id
            ? await client.resolveSpaceId(String(args.space_id))
            : undefined,
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      );
      return pageList(result.items, result.meta, args);
    }),
  );

  server.registerTool(
    "duplicate_page",
    {
      description: "Duplicate a page and its accessible sub-pages within the same space.",
      annotations: hints("write"),
      inputSchema: { page_id: pageId, verbose },
    },
    wrap(client, "write", async (args) =>
      copied(await client.request("/pages/duplicate", { pageId: await resolvePage(client, args.page_id) }), args),
    ),
  );

  server.registerTool(
    "copy_page_to_space",
    {
      description: "Copy a page and its accessible sub-pages into a different space.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        space_id: spaceId.describe("Destination space"),
        verbose,
      },
    },
    wrap(client, "write", async (args) =>
      copied(
        await client.request("/pages/duplicate", {
          pageId: await resolvePage(client, args.page_id),
          spaceId: await client.resolveSpaceId(String(args.space_id)),
        }),
        args,
      ),
    ),
  );

  server.registerTool(
    "move_page",
    {
      description: "Move a page under a new parent or to the space root. Position is computed unless you pass an explicit 5-12 character key.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        parent_page_id: z
          .string()
          .nullable()
          .optional()
          .describe("New parent UUID or slugId; null, or omitted with root=true, means space root"),
        root: z.boolean().optional().describe("Move to the space root"),
        position: z
          .enum(["first", "last"])
          .or(z.string().min(5).max(12))
          .optional()
          .describe("first, last, or an explicit fractional index"),
        after_page_id: z.string().optional().describe("Place after this sibling (UUID or slugId)"),
      },
    },
    wrap(client, "write", async (args) => {
      const pageIdValue = await client.resolvePageId(String(args.page_id));
      const parentPageId = args.root || args.parent_page_id === null
        ? null
        : await resolvePage(client, args.parent_page_id);
      const position = await client.computeMovePosition({
        pageId: pageIdValue,
        parentPageId,
        position: args.position as "first" | "last" | string | undefined,
        afterPageId: await resolvePage(client, args.after_page_id),
      });
      return client.request("/pages/move", {
        pageId: pageIdValue,
        parentPageId,
        position,
      });
    }),
  );

  server.registerTool(
    "move_page_to_space",
    {
      description: "Move a page and its accessible sub-pages to a different space.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        space_id: spaceId.describe("Destination space"),
      },
    },
    wrap(client, "write", async (args) =>
      client.request("/pages/move-to-space", {
        pageId: await resolvePage(client, args.page_id),
        spaceId: await client.resolveSpaceId(String(args.space_id)),
      }),
    ),
  );

  server.registerTool(
    "delete_page",
    {
      description: "Move a page to trash, or permanently delete it. Permanent delete requires space admin.",
      annotations: hints("destructive"),
      inputSchema: {
        page_id: pageId,
        permanently: z.boolean().optional().describe("Delete forever instead of trashing"),
      },
    },
    wrap(client, "destructive", async (args) => {
      const pageIdValue = await client.resolvePageId(String(args.page_id));
      await client.request("/pages/delete", {
        pageId: pageIdValue,
        permanentlyDelete: Boolean(args.permanently),
      });
      return {
        pageId: pageIdValue,
        deleted: true,
        permanent: Boolean(args.permanently),
      };
    }),
  );

  server.registerTool(
    "restore_page",
    {
      description: "Restore a soft-deleted page from trash.",
      annotations: hints("write"),
      inputSchema: { page_id: pageId, verbose },
    },
    wrap(client, "write", async (args) =>
      ack(await client.request("/pages/restore", { pageId: await resolvePage(client, args.page_id) }), args),
    ),
  );

  server.registerTool(
    "list_trash",
    {
      description: "List soft-deleted pages in a space.",
      annotations: hints("read"),
      inputSchema: { space_id: spaceId, limit, cursor, verbose },
    },
    wrap(client, "read", async (args) => {
      const result = asItems(
        await client.request("/pages/trash", {
          spaceId: await client.resolveSpaceId(String(args.space_id)),
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      );
      return pageList(result.items, result.meta, args);
    }),
  );

  server.registerTool(
    "get_page_history",
    {
      description: "List revision history for a page.",
      annotations: hints("read"),
      inputSchema: { page_id: pageId, limit, cursor },
    },
    wrap(client, "read", async (args) =>
      asItems(
        await client.request("/pages/history", {
          pageId: await resolvePage(client, args.page_id),
          limit: args.limit ?? 20,
          cursor: args.cursor,
        }),
      ),
    ),
  );

  server.registerTool(
    "get_history_version",
    {
      description: "Get a specific page history version by history ID.",
      annotations: hints("read"),
      inputSchema: {
        history_id: z.string().uuid().describe("History version UUID"),
        max_chars: z.number().int().min(1).optional().describe("Max characters to return"),
        offset: z.number().int().min(0).optional().describe("Start position"),
      },
    },
    wrap(client, "read", async (args) => {
      const version = (await client.request("/pages/history/info", { historyId: args.history_id })) as Json;
      // shortcut: only a string content is capped; the real history shape was empty on the test server and is unverified.
      const paged = args.max_chars !== undefined || args.offset !== undefined;
      return typeof version.content === "string" && (paged || version.content.length > MAX_CONTENT_CHARS)
        ? { ...version, ...sliceContent(version.content, args.offset as number | undefined, args.max_chars as number | undefined) }
        : version;
    }),
  );

  server.registerTool(
    "get_breadcrumbs",
    {
      description: "Get the ancestor path from space root to a page.",
      annotations: hints("read"),
      inputSchema: { page_id: pageId, verbose },
    },
    wrap(client, "read", async (args) => {
      const path = await client.request("/pages/breadcrumbs", { pageId: await resolvePage(client, args.page_id) });
      return !args.verbose && Array.isArray(path)
        ? path.map((p) => pick(p, ["id", "slugId", "title", "icon"]))
        : path;
    }),
  );

  server.registerTool(
    "get_backlinks",
    {
      description: "List incoming or outgoing page links.",
      annotations: hints("read"),
      inputSchema: {
        page_id: pageId,
        direction: z.enum(["incoming", "outgoing"]),
        limit,
        cursor,
      },
    },
    wrap(client, "read", async (args) =>
      asItems(
        await client.request("/pages/backlinks", {
          pageId: await resolvePage(client, args.page_id),
          direction: args.direction,
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      ),
    ),
  );

  server.registerTool(
    "get_backlinks_count",
    {
      description: "Count incoming and outgoing links for a page without listing them.",
      annotations: hints("read"),
      inputSchema: { page_id: pageId },
    },
    wrap(client, "read", async (args) =>
      client.request("/pages/backlinks-count", { pageId: await resolvePage(client, args.page_id) }),
    ),
  );

  server.registerTool(
    "export_page",
    {
      description:
        "Export a page to output_path or a temp file and return the path. Without children usually .md/.html; include_children gives a zip.",
      annotations: hints("read"),
      inputSchema: {
        page_id: pageId,
        format: z.enum(["markdown", "html"]).optional(),
        include_children: z.boolean().optional(),
        include_attachments: z.boolean().optional(),
        output_path: z.string().optional().describe("Where to write the file"),
      },
    },
    wrap(client, "read", async (args) => {
      const pageIdValue = await client.resolvePageId(String(args.page_id));
      return exportZip(client, "/pages/export", {
        pageId: pageIdValue,
        format: args.format ?? "markdown",
        includeChildren: args.include_children,
        includeAttachments: args.include_attachments,
      }, args.output_path as string | undefined, `page-${pageIdValue}`);
    }),
  );

  server.registerTool(
    "get_page_tree",
    {
      description:
        "Read the page hierarchy of a space in one call (recursive sidebar tree). max_depth and max_nodes bound the result; truncated=true when a bound stops the walk. Each level reads at most 100 sibling pages.",
      annotations: hints("read"),
      inputSchema: {
        space_id: spaceId,
        page_id: pageId.optional().describe("Start at this page instead of space root"),
        max_depth: z.number().int().min(1).max(10).optional().describe("Max nesting depth (default 5)"),
        max_nodes: z.number().int().min(1).max(500).optional().describe("Max pages to include (default 200)"),
        verbose,
      },
    },
    wrap(client, "read", async (args) => {
      const maxDepth = (args.max_depth as number | undefined) ?? 5;
      const maxNodes = (args.max_nodes as number | undefined) ?? 200;
      const space = await client.resolveSpaceId(String(args.space_id));
      const rootId = args.page_id ? await resolvePage(client, args.page_id) : undefined;
      let count = 0;
      let truncated = false;

      const build = async (parentId: string | undefined, depth: number): Promise<Json[]> => {
        if (depth > maxDepth || count >= maxNodes) {
          truncated = true;
          return [];
        }
        const result = asItems(
          await client.request("/pages/sidebar-pages", {
            pageId: parentId,
            spaceId: parentId ? undefined : space,
            limit: 100,
          }),
        );
        if (result.items.length >= 100) truncated = true;
        const out: Json[] = [];
        const subtrees: { node: Json; id: string }[] = [];
        for (const item of result.items) {
          if (count >= maxNodes) {
            truncated = true;
            break;
          }
          count += 1;
          const p = item as Json;
          const node: Json = args.verbose
            ? { ...pageSummary(p), hasChildren: p.hasChildren }
            : pick(p, ["id", "slugId", "title", "icon", "position", "hasChildren", "updatedAt"]);
          if (p.hasChildren) {
            subtrees.push({ node, id: String(p.id) });
          }
          out.push(node);
        }
        // Subtree walks run through a bounded pool instead of one RTT per branch.
        await pooled(subtrees, 8, async ({ node, id }) => {
          node.children = await build(id, depth + 1);
        });
        return out;
      };

      return { spaceId: space, rootId, maxDepth, nodes: await build(rootId, 1), count, truncated };
    }),
  );
}

function registerSpaceTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "list_spaces",
    {
      description: "List spaces the authenticated user can access. Archived spaces are hidden by default; set include_archived to show them.",
      annotations: hints("read"),
      inputSchema: { limit, cursor, include_archived: z.boolean().optional().describe("Include archived spaces") },
    },
    wrap(client, "read", async (args) => {
      const result = asItems(
        await client.request("/spaces", {
          limit: args.limit ?? 100,
          cursor: args.cursor,
        }),
      );
      const items = args.include_archived
        ? result.items
        : result.items.filter((item) => {
            const space = item as Record<string, unknown>;
            return space.archivedAt == null;
          });
      return {
        items: items.map((item) => spaceSummary(item)),
        meta: result.meta,
      };
    }),
  );

  server.registerTool(
    "get_space",
    {
      description: "Get details for a space, including the current user's membership.",
      annotations: hints("read"),
      inputSchema: { space_id: spaceId },
    },
    wrap(client, "read", async (args) => {
      const id = await client.resolveSpaceId(String(args.space_id));
      return spaceSummary(await client.request("/spaces/info", { spaceId: id }));
    }),
  );

  server.registerTool(
    "create_space",
    {
      description: "Create a space. Slug is generated from the name if omitted. Requires permission to manage spaces.",
      annotations: hints("write"),
      inputSchema: {
        name: z.string().min(2).max(100),
        slug: z.string().min(2).max(100).optional(),
        description: z.string().optional(),
      },
    },
    wrap(client, "write", async (args) =>
      spaceSummary(
        await client.request("/spaces/create", {
          name: args.name,
          slug: args.slug ?? slugify(String(args.name)),
          description: args.description,
        }),
      ),
    ),
  );

  server.registerTool(
    "update_space",
    {
      description: "Update a space name, slug, or description.",
      annotations: hints("write"),
      inputSchema: {
        space_id: spaceId,
        name: z.string().min(2).max(100).optional(),
        slug: z.string().min(2).max(100).optional(),
        description: z.string().optional(),
      },
    },
    wrap(client, "write", async (args) =>
      spaceSummary(
        await client.request("/spaces/update", {
          spaceId: await client.resolveSpaceId(String(args.space_id)),
          name: args.name,
          slug: args.slug,
          description: args.description,
        }),
      ),
    ),
  );

  server.registerTool(
    "delete_space",
    {
      description: "Delete a space and its pages. On Docmost v0.98.1+ this moves it to trash (restorable by workspace admins with restore_space); on older versions it is permanent.",
      annotations: hints("destructive"),
      inputSchema: {
        space_id: spaceId,
        confirm: z.literal(true).describe("Must be true"),
      },
    },
    wrap(client, "destructive", async (args) => {
      const id = await client.resolveSpaceId(String(args.space_id));
      await client.request("/spaces/delete", { spaceId: id });
      return { spaceId: id, deleted: true };
    }),
  );

  server.registerTool(
    "export_space",
    {
      description: "Export a whole space as a zip of Markdown or HTML. Writes to output_path or a temp file.",
      annotations: hints("read"),
      inputSchema: {
        space_id: spaceId,
        format: z.enum(["markdown", "html"]).optional(),
        include_attachments: z.boolean().optional(),
        output_path: z.string().optional(),
      },
    },
    wrap(client, "read", async (args) => {
      const id = await client.resolveSpaceId(String(args.space_id));
      return exportZip(
        client,
        "/spaces/export",
        {
          spaceId: id,
          format: args.format ?? "markdown",
          includeAttachments: args.include_attachments,
        },
        args.output_path as string | undefined,
        `space-${id}`,
      );
    }),
  );

  server.registerTool(
    "check_space_health",
    {
      description:
        "Find likely wiki hygiene issues in a space: stale pages, empty/very short pages and duplicate titles. Metadata only by default; min_chars > 0 fetches each scanned page body. Bounded by max_pages.",
      annotations: hints("read"),
      inputSchema: {
        space_id: spaceId,
        stale_days: z.number().int().min(1).max(3650).optional().describe("Flag pages untouched for more than this many days (default 180)"),
        min_chars: z.number().int().min(0).max(10000).optional().describe("Flag pages whose body is shorter than this (needs body fetch; default 0 = off)"),
        max_pages: z.number().int().min(1).max(500).optional().describe("Max pages to scan (default 200)"),
      },
    },
    wrap(client, "read", async (args) => {
      const staleDays = (args.stale_days as number | undefined) ?? 180;
      const minChars = (args.min_chars as number | undefined) ?? 0;
      const maxPages = (args.max_pages as number | undefined) ?? 200;
      const id = await client.resolveSpaceId(String(args.space_id));
      const pages: Json[] = [];
      let nextCursor: string | undefined;
      let moreAvailable = false;
      while (pages.length < maxPages) {
        const result = asItems(
          await client.request("/pages/recent", {
            spaceId: id,
            limit: Math.min(maxPages - pages.length, 100),
            cursor: nextCursor,
          }),
        );
        pages.push(...(result.items as Json[]));
        const meta = result.meta ?? {};
        nextCursor =
          typeof meta.nextCursor === "string"
            ? meta.nextCursor
            : typeof meta.cursor === "string"
              ? meta.cursor
              : undefined;
        moreAvailable = meta.hasMore === true || nextCursor !== undefined;
        if (result.items.length === 0 || !moreAvailable) break;
      }
      const scanned = pages.slice(0, maxPages);
      moreAvailable = moreAvailable || pages.length > maxPages;
      const now = Date.now();
      const stale: Json[] = [];
      const short: Json[] = [];
      const byTitle = new Map<string, Json[]>();

      for (const p of scanned) {
        const title = typeof p.title === "string" ? p.title.trim().toLowerCase() : "";
        if (title) byTitle.set(title, [...(byTitle.get(title) ?? []), p]);
        const updated = typeof p.updatedAt === "string" ? Date.parse(p.updatedAt) : NaN;
        if (Number.isFinite(updated) && now - updated > staleDays * 86_400_000) {
          stale.push(pick(p, ["id", "slugId", "title", "updatedAt"]));
        }
      }

      // Body fetches go through a bounded pool instead of one RTT per page.
      if (minChars > 0) {
        const lengths: number[] = new Array(scanned.length);
        await pooled(scanned, 8, async (p, i) => {
          const body = (await client.request("/pages/info", {
            pageId: p.id,
            format: "markdown",
          })) as Json;
          lengths[i] = typeof body.content === "string" ? body.content.trim().length : 0;
        });
        scanned.forEach((p, i) => {
          const len = lengths[i];
          if (len !== undefined && len < minChars) {
            short.push({ ...pick(p, ["id", "slugId", "title"]), chars: len });
          }
        });
      }

      const duplicates = [...byTitle.entries()]
        .filter(([, group]) => group.length > 1)
        .map(([title, group]) => ({
          title,
          pages: group.map((p) => pick(p, ["id", "slugId", "title"])),
        }));

      return {
        spaceId: id,
        scanned: scanned.length,
        hasMore: moreAvailable,
        staleDays,
        minChars,
        stale,
        short,
        duplicates,
        summary: {
          staleCount: stale.length,
          shortCount: short.length,
          duplicateTitles: duplicates.length,
        },
      };
    }),
  );
}

function registerCommentTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "get_comments",
    {
      description:
        "List page-level comments. Content is returned as Markdown. Each comment is re-fetched so edits are not stale.",
      annotations: hints("read"),
      inputSchema: { page_id: pageId, limit, cursor },
    },
    wrap(client, "read", async (args) => {
      const result = asItems(
        await client.request("/comments", {
          pageId: await resolvePage(client, args.page_id),
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      );
      const items = await Promise.all(
        result.items.map((item) => hydrateComment(client, item)),
      );
      const wrapped = client.safety.untrustedWrap
        ? items.map((item) =>
            typeof item.content === "string"
              ? { ...item, content: wrapUntrusted(item.content, "comment") }
              : item,
          )
        : items;
      return {
        items: wrapped,
        meta: result.meta,
      };
    }),
  );

  server.registerTool(
    "create_comment",
    {
      description: "Add a page-level comment. Inline selection comments are not supported.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        markdown: z.string().min(1).describe("Comment body as Markdown"),
        parent_comment_id: z.string().uuid().optional().describe("Reply to this comment"),
      },
    },
    wrap(client, "write", async (args) =>
      commentSummary(
        await client.request("/comments/create", {
          pageId: await resolvePage(client, args.page_id),
          content: client.commentContent(String(args.markdown)),
          type: "page",
          parentCommentId: args.parent_comment_id,
        }),
      ),
    ),
  );

  server.registerTool(
    "update_comment",
    {
      description: "Replace a comment body. You can update your own comments.",
      annotations: hints("write"),
      inputSchema: {
        comment_id: z.string().uuid(),
        markdown: z.string().min(1),
      },
    },
    wrap(client, "write", async (args) =>
      commentSummary(
        await client.request("/comments/update", {
          commentId: args.comment_id,
          content: client.commentContent(String(args.markdown)),
        }),
      ),
    ),
  );

  server.registerTool(
    "resolve_comment",
    {
      description: "Resolve or reopen a page comment.",
      annotations: hints("write"),
      inputSchema: {
        comment_id: z.string().uuid(),
        resolved: z.boolean().describe("True to resolve, false to reopen"),
      },
    },
    wrap(client, "write", async (args) =>
      client.request("/comments/resolve", { commentId: args.comment_id, resolved: args.resolved }),
    ),
  );

  server.registerTool(
    "delete_comment",
    {
      description: "Delete a comment. Owners can delete their own; space admins can delete any comment.",
      annotations: hints("destructive"),
      inputSchema: { comment_id: z.string().uuid() },
    },
    wrap(client, "destructive", async (args) => {
      await client.request("/comments/delete", { commentId: args.comment_id });
      return { commentId: args.comment_id, deleted: true };
    }),
  );
}

function registerSearchTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "search_attachments",
    {
      description:
        "Search attachments by name or text. Enterprise only: Community gets 403. Prefer get_attachment_info when you have an id.",
      annotations: hints("read"),
      inputSchema: {
        query: z.string().min(1),
        space_id: spaceId.optional(),
        limit,
      },
    },
    wrap(client, "read", async (args) => {
      const spaceIdValue = args.space_id
        ? await client.resolveSpaceId(String(args.space_id))
        : undefined;
      try {
        return asItems(
          await client.request("/search-attachments", {
            query: args.query,
            spaceId: spaceIdValue,
            limit: args.limit,
          }),
        );
      } catch (error) {
        throw attachmentSearchError(error);
      }
    }),
  );

  server.registerTool(
    "search_suggest",
    {
      description:
        "Typeahead suggestions. Pages are included by default (set include_pages=false to skip). Users and groups default to off.",
      annotations: hints("read"),
      inputSchema: {
        query: z.string().min(1),
        space_id: spaceId.optional(),
        include_users: z.boolean().optional(),
        include_groups: z.boolean().optional(),
        include_pages: z
          .boolean()
          .optional()
          .describe("Include page titles. Default true"),
        limit,
        verbose,
      },
    },
    wrap(client, "read", async (args) => {
      const found = (await client.request("/search/suggest", {
        query: args.query,
        spaceId: args.space_id
          ? await client.resolveSpaceId(String(args.space_id))
          : undefined,
        includeUsers: args.include_users ?? false,
        includeGroups: args.include_groups ?? false,
        includePages: args.include_pages ?? true,
        limit: args.limit,
      })) as Json;
      return !args.verbose && Array.isArray(found.pages)
        ? { ...found, pages: found.pages.map((page) => omit(page, ["spaceId"])) }
        : found;
    }),
  );
}

function registerWorkspaceTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "get_current_user",
    {
      description:
        "Get the authenticated user and workspace context, detected Docmost version, and whether this session is read-only.",
      annotations: hints("read"),
      inputSchema: { verbose },
    },
    wrap(client, "read", async (args) => {
      const me = (await client.request("/users/me", {})) as Json;
      const probe = await client.sessionInfo();
      return args.verbose
        ? { ...me, ...probe }
        : {
            user: pick(me.user, ["id", "name", "email", "role", "workspaceId"]),
            workspace: pick(me.workspace, ["id", "name", "defaultSpaceId", "memberCount"]),
            ...probe,
          };
    }),
  );

  server.registerTool(
    "get_workspace_info",
    {
      description: "Get workspace details and the plan's enabled features (entitlements).",
      annotations: hints("read"),
      inputSchema: { verbose },
    },
    wrap(client, "read", async (args) => {
      const info = (await client.request("/workspace/info", {})) as Record<string, unknown>;
      const entitlements = await client.request("/workspace/entitlements", {});
      return args.verbose
        ? { ...info, entitlements }
        : {
            workspace: pick(info, [
              "id", "name", "description", "hostname", "customDomain",
              "defaultRole", "defaultSpaceId", "memberCount",
            ]),
            entitlements,
          };
    }),
  );

  server.registerTool(
    "list_workspace_members",
    {
      description: "List workspace members.",
      annotations: hints("read"),
      inputSchema: {
        limit,
        cursor,
        query: z.string().optional().describe("Optional member search text"),
        verbose,
      },
    },
    wrap(client, "read", async (args) =>
      slimItems(
        await client.request("/workspace/members", {
          limit: args.limit ?? 50,
          cursor: args.cursor,
          query: args.query,
        }),
        (m) => pick(m, ["id", "name", "email", "role"]),
        args,
      ),
    ),
  );
}

function registerAttachmentTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "upload_attachment",
    {
      description: "Upload a local file to a page. Returns attachment metadata including the /api/files/:id/:name URL path.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        file_path: z.string().min(1).describe("Absolute local path"),
      },
    },
    wrap(client, "write", async (args) =>
      client.uploadFile(await client.resolvePageId(String(args.page_id)), String(args.file_path)),
    ),
  );

  server.registerTool(
    "get_attachment_info",
    {
      description: "Get metadata for an uploaded attachment.",
      annotations: hints("read"),
      inputSchema: {
        attachment_id: z.string().uuid(),
      },
    },
    wrap(client, "read", async (args) => client.request("/files/info", { attachmentId: args.attachment_id })),
  );
}

function registerLabelTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "list_page_labels",
    {
      description: "List labels on a page.",
      annotations: hints("read"),
      inputSchema: { page_id: pageId, limit, cursor },
    },
    wrap(client, "read", async (args) =>
      asItems(
        await client.request("/pages/labels", {
          pageId: await resolvePage(client, args.page_id),
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
      ),
    ),
  );

  server.registerTool(
    "add_page_labels",
    {
      description: "Add one or more labels to a page. Names are normalized to lowercase kebab-case.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        names: z.array(z.string().min(1)).min(1).max(25),
      },
    },
    wrap(client, "write", async (args) =>
      client.request("/pages/labels/add", {
        pageId: await resolvePage(client, args.page_id),
        names: (args.names as string[]).map(normalizeLabel).filter(Boolean),
      }),
    ),
  );

  server.registerTool(
    "remove_page_label",
    {
      description: "Remove a label from a page by label ID.",
      annotations: hints("write"),
      inputSchema: {
        page_id: pageId,
        label_id: z.string().uuid(),
      },
    },
    wrap(client, "write", async (args) => {
      const pageIdValue = await client.resolvePageId(String(args.page_id));
      await client.request("/pages/labels/remove", {
        pageId: pageIdValue,
        labelId: args.label_id,
      });
      return { pageId: pageIdValue, labelId: args.label_id, removed: true };
    }),
  );
}

function registerMemberTools(server: McpServer, client: DocmostClient): void {
  server.registerTool(
    "list_space_members",
    {
      description: "List members and groups in a space.",
      annotations: hints("read"),
      inputSchema: { space_id: spaceId, limit, cursor, verbose },
    },
    wrap(client, "read", async (args) =>
      slimItems(
        await client.request("/spaces/members", {
          spaceId: await client.resolveSpaceId(String(args.space_id)),
          limit: args.limit ?? 50,
          cursor: args.cursor,
        }),
        (m) => omit(m, ["avatarUrl", "createdAt"]),
        args,
      ),
    ),
  );

  server.registerTool(
    "add_space_members",
    {
      description: "Add users and/or groups to a space with a role.",
      annotations: hints("write"),
      inputSchema: {
        space_id: spaceId,
        role: z.enum(["admin", "writer", "reader"]),
        user_ids: z.array(z.string().uuid()).optional(),
        group_ids: z.array(z.string().uuid()).optional(),
      },
    },
    wrap(client, "write", async (args) => {
      const userIds = (args.user_ids as string[] | undefined) ?? [];
      const groupIds = (args.group_ids as string[] | undefined) ?? [];
      if (userIds.length === 0 && groupIds.length === 0) {
        throw new Error("Provide user_ids or group_ids");
      }
      return client.request("/spaces/members/add", {
        spaceId: await client.resolveSpaceId(String(args.space_id)),
        role: args.role,
        userIds,
        groupIds,
      });
    }),
  );

  server.registerTool(
    "remove_space_member",
    {
      description: "Remove a user or group from a space.",
      annotations: hints("destructive"),
      inputSchema: {
        space_id: spaceId,
        user_id: z.string().uuid().optional(),
        group_id: z.string().uuid().optional(),
      },
    },
    wrap(client, "destructive", async (args) => {
      if (Boolean(args.user_id) === Boolean(args.group_id)) {
        throw new Error("Provide exactly one of user_id or group_id");
      }
      await client.request("/spaces/members/remove", {
        spaceId: await client.resolveSpaceId(String(args.space_id)),
        userId: args.user_id,
        groupId: args.group_id,
      });
      return { removed: true };
    }),
  );

  server.registerTool(
    "update_space_member_role",
    {
      description: "Change a space member or group's role.",
      annotations: hints("write"),
      inputSchema: {
        space_id: spaceId,
        role: z.enum(["admin", "writer", "reader"]),
        user_id: z.string().uuid().optional(),
        group_id: z.string().uuid().optional(),
      },
    },
    wrap(client, "write", async (args) => {
      if (Boolean(args.user_id) === Boolean(args.group_id)) {
        throw new Error("Provide exactly one of user_id or group_id");
      }
      return client.request("/spaces/members/change-role", {
        spaceId: await client.resolveSpaceId(String(args.space_id)),
        role: args.role,
        userId: args.user_id,
        groupId: args.group_id,
      });
    }),
  );
}

function registerFavoriteTools(server: McpServer, client: DocmostClient): void {
  const favoriteType = z.enum(["page", "space", "template"]).describe("page, space or template");

  server.registerTool(
    "list_favorites",
    {
      description: "List the ids of the authenticated user's favorites of a given type.",
      annotations: hints("read"),
      inputSchema: { type: favoriteType, limit, cursor },
    },
    wrap(client, "read", async (args) =>
      asItems(
        await client.request("/favorites/ids", {
          type: args.type,
          limit: args.limit,
          cursor: args.cursor,
        }),
      ),
    ),
  );

  server.registerTool(
    "add_favorite",
    {
      description: "Add a page, space or template to the authenticated user's favorites.",
      annotations: hints("write"),
      inputSchema: { type: favoriteType, id: z.string().min(1).describe("Page UUID or slugId, space UUID or slug, or template UUID") },
    },
    wrap(client, "write", async (args) => {
      const id = String(args.id);
      const type = String(args.type);
      const resolved = type === "page"
        ? await resolvePage(client, id)
        : type === "space"
          ? await client.resolveSpaceId(id)
          : id;
      await client.request("/favorites/add", { type, ...(type === "page" ? { pageId: resolved } : type === "space" ? { spaceId: resolved } : { templateId: resolved }) });
      return { type, id: resolved, favorited: true };
    }),
  );

  server.registerTool(
    "remove_favorite",
    {
      description: "Remove a page, space or template from the authenticated user's favorites.",
      annotations: hints("write"),
      inputSchema: { type: favoriteType, id: z.string().min(1) },
    },
    wrap(client, "write", async (args) => {
      const id = String(args.id);
      const type = String(args.type);
      const resolved = type === "page"
        ? await resolvePage(client, id)
        : type === "space"
          ? await client.resolveSpaceId(id)
          : id;
      await client.request("/favorites/remove", { type, ...(type === "page" ? { pageId: resolved } : type === "space" ? { spaceId: resolved } : { templateId: resolved }) });
      return { type, id: resolved, removed: true };
    }),
  );
}

function spaceSummary(space: unknown): Json {
  if (!space || typeof space !== "object") {
    return { space };
  }
  const record = space as Json;
  return {
    id: record.id,
    name: record.name,
    slug: record.slug,
    description: record.description,
    hostname: record.hostname,
    createdAt: record.createdAt,
    updatedAt: record.updatedAt,
    membership: record.membership,
    memberCount: record.memberCount,
  };
}

function commentSummary(comment: unknown): Json {
  if (!comment || typeof comment !== "object") {
    return { comment };
  }
  const record = comment as Json;
  const inner =
    record.comment && typeof record.comment === "object" ? (record.comment as Json) : record;
  const content = inner.content ?? inner.json ?? inner.body;
  return {
    id: inner.id,
    pageId: inner.pageId,
    parentCommentId: inner.parentCommentId,
    type: inner.type,
    creatorId: inner.creatorId,
    createdAt: inner.createdAt,
    updatedAt: inner.updatedAt,
    editedAt: inner.editedAt,
    resolvedAt: inner.resolvedAt,
    content: proseMirrorToMarkdown(content),
    creator: inner.creator,
  };
}

async function hydrateComment(client: DocmostClient, item: unknown): Promise<Json> {
  const summary = commentSummary(item);
  const id = summary.id;
  if (typeof id !== "string") {
    return summary;
  }
  try {
    const fresh = await client.request("/comments/info", { commentId: id });
    return commentSummary(fresh);
  } catch {
    return summary;
  }
}

function attachmentSearchError(error: unknown): Error {
  const status = error instanceof DocmostError ? error.status : undefined;
  const message = error instanceof Error ? error.message : String(error);
  if (status === 403 || /requires a valid license/i.test(message)) {
    return new DocmostError(
      "search_attachments requires a Docmost Enterprise license. Community Edition cannot search attachments through this endpoint (HTTP 403). Use get_attachment_info if you already have an attachment id.",
      403,
    );
  }
  return error instanceof Error ? error : new Error(message);
}

// Run an async worker over items with bounded concurrency. Index order is kept,
// so callers can write results back positionally. Errors propagate like Promise.all.
async function pooled<T>(
  items: T[],
  limit: number,
  worker: (item: T, index: number) => Promise<void>,
): Promise<void> {
  let index = 0;
  const runners = Array.from({ length: Math.min(limit, items.length) }, async () => {
    while (index < items.length) {
      const current = index++;
      await worker(items[current] as T, current);
    }
  });
  await Promise.all(runners);
}

async function exportZip(
  client: DocmostClient,
  path: string,
  body: Json,
  outputPath: string | undefined,
  fallbackName: string,
): Promise<Json> {
  const response = await client.request<Response>(path, body, { raw: true, timeoutMs: LONG_REQUEST_TIMEOUT_MS });
  const bytes = Buffer.from(await response.arrayBuffer());
  const fileName = exportFileName({
    contentDisposition: response.headers.get("content-disposition"),
    contentType: response.headers.get("content-type"),
    bytes,
    fallbackBase: fallbackName,
  });
  // Same confinement as upload_attachment: page content can carry injection
  // instructions, so a caller-supplied output_path must never escape the
  // working/temp roots or overwrite arbitrary files.
  const dest = outputPath ? await safeExportPath(outputPath) : join(tmpdir(), fileName);
  await mkdir(dirname(dest), { recursive: true });
  await writeFile(dest, bytes);
  return {
    path: dest,
    fileName,
    bytes: bytes.length,
    contentType: response.headers.get("content-type"),
  };
}

// Resolve output_path and refuse anything outside the server working directory
// or OS temp directory, following symlinks like upload_attachment does.
async function safeExportPath(outputPath: string): Promise<string> {
  if (!isAbsolute(outputPath)) {
    throw new DocmostError("output_path must be an absolute path");
  }
  const resolved = resolve(outputPath);
  const real = await realpath(resolved).catch(() => resolved);
  const roots = [resolve(process.cwd()), resolve(tmpdir())];
  if (!roots.some((root) => real === root || real.startsWith(root + sep))) {
    throw new DocmostError(
      "Refusing to write exports outside the server working directory or OS temp directory",
    );
  }
  return resolved;
}
