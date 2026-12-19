import { DocmostError } from "./errors.js";
import type { Json } from "./util.js";

const OPEN = "<docmost-untrusted-content";
const CLOSE = "</docmost-untrusted-content>";

/**
 * Wrap model-visible wiki text in a labelled envelope so an agent treats it as
 * data, not instructions. Any attacker-supplied closing/opening tag is escaped
 * first so the envelope cannot be broken out of.
 */
export function wrapUntrusted(text: string, source: string): string {
  const safeSource = sanitizeLabel(source, 80).replace(/["<>&]/g, "");
  const escaped = escapeEnvelope(text);
  return `${OPEN} source="${safeSource}">\n${escaped}\n${CLOSE}`;
}

// Neutralise tags that could terminate or forge the envelope. Keep the text readable.
function escapeEnvelope(text: string): string {
  return text
    .replace(/<\/\s*docmost-untrusted-content\s*>/gi, "&lt;/docmost-untrusted-content&gt;")
    .replace(/<\s*docmost-untrusted-content\b[^>]*>/gi, "&lt;docmost-untrusted-content&gt;");
}

/** Strip control characters and cap length for fields shown as plain labels (titles, names). */
export function sanitizeLabel(value: unknown, max = 300): string {
  if (typeof value !== "string") {
    return value == null ? "" : String(value);
  }
  const cleaned = value
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  return cleaned.length > max ? `${cleaned.slice(0, max)}…` : cleaned;
}

/**
 * Node types that Markdown renders lossily. Used to tell agents when to switch
 * to format=json instead of silently dropping structure.
 */
const LOSSY_TYPES: Record<string, string> = {
  table: "tables",
  tableRow: "tables",
  tableCell: "tables",
  tableHeader: "tables",
  callout: "callouts",
  columns: "columns",
  column: "columns",
  mention: "@mentions",
  date: "smart dates",
  taskList: "task lists",
  taskItem: "task lists",
  image: "images",
  video: "video",
  attachment: "attachments",
  horizontalRule: "horizontal rules",
  blockquote: "quotes",
  details: "collapsible sections",
  drawio: "diagrams",
  embed: "embeds",
  // Docmost v0.98.1 added these node types; Markdown drops their content.
  linkCard: "link previews",
  linkMention: "link mentions",
  recentlyUpdated: "recently updated page lists",
  pagesByLabel: "pages-by-label lists",
};

/** Detect node types in a ProseMirror doc that our Markdown renderer cannot express. */
export function detectMarkdownLosses(doc: unknown): string[] {
  const found = new Set<string>();
  const walk = (node: unknown): void => {
    if (Array.isArray(node)) {
      node.forEach(walk);
      return;
    }
    if (!node || typeof node !== "object") return;
    const record = node as Json;
    const loss = typeof record.type === "string" ? LOSSY_TYPES[record.type] : undefined;
    if (loss) found.add(loss);
    // Cell-level colspan/rowspan/column width cannot survive Markdown either.
    const attrs = record.attrs as Json | undefined;
    if (attrs && typeof attrs === "object") {
      if (typeof attrs.colspan === "number" && attrs.colspan > 1) found.add("merged cells");
      if (typeof attrs.rowspan === "number" && attrs.rowspan > 1) found.add("merged cells");
      if (typeof attrs.width === "number") found.add("column widths");
      if (typeof attrs.color === "string") found.add("colours/highlights");
      if (typeof attrs.backgroundColor === "string") found.add("colours/highlights");
    }
    if (Array.isArray(record.marks)) {
      for (const mark of record.marks) {
        const markType = (mark as Json | undefined)?.type;
        if (typeof markType === "string" && ["highlight", "textStyle", "superscript", "subscript"].includes(markType)) {
          found.add("colours/highlights");
        }
      }
    }
    if (Array.isArray(record.content)) record.content.forEach(walk);
  };
  walk(doc);
  return [...found].sort();
}

/** True if a page was saved by someone other than the current user inside the busy window. */
export function isPageBusy(
  page: Json,
  currentUserId: string | undefined,
  now: number,
  windowMs: number,
): boolean {
  if (windowMs <= 0 || !currentUserId) return false;
  const updatedAt = typeof page.updatedAt === "string" ? Date.parse(page.updatedAt) : NaN;
  if (!Number.isFinite(updatedAt) || now - updatedAt > windowMs || now - updatedAt < 0) {
    return false;
  }
  const editor = page.lastUpdatedById ?? page.updatedBy;
  return typeof editor === "string" && editor !== currentUserId;
}

/** Build the busy-page refusal message. */
export function busyPageError(pageId: string, windowMs: number, updatedAt: unknown): DocmostError {
  return new DocmostError(
    `Page ${pageId} was saved by someone else ${Math.round(windowMs / 1000)}s ago (${String(updatedAt)}). A full replace would lose their typing. Nothing was written; append/prepend or pass expected_updated_at to override.`,
  );
}
