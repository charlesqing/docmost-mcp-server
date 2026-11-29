#!/usr/bin/env node
// Publish a Markdown file to a Docmost site through the MCP Streamable HTTP endpoint.
//
// Usage:
//   MCP_BASE_URL=http://mcp.example.com:3001 DOCMOST_HTTP_TOKEN=<token> \
//     node scripts/publish-article.mjs --title "My title" --file ./article.md \
//     [--space <space-id-or-name>] [--dry-run]
//
// Requires the MCP server to be running with DOCMOST_TRANSPORT=http.

import { readFileSync } from "node:fs";
import { resolve } from "node:path";

function arg(name, fallback = undefined) {
  const index = process.argv.indexOf(`--${name}`);
  return index >= 0 ? process.argv[index + 1] : fallback;
}

const base = process.env.MCP_BASE_URL ?? "http://127.0.0.1:3001";
const endpoint = process.env.DOCMOST_HTTP_PATH ?? "/mcp";
const token = process.env.DOCMOST_HTTP_TOKEN ?? "";
const url = `${base}${endpoint}`;
const title = arg("title");
const file = arg("file");
const spaceHint = arg("space");
const dryRun = process.argv.includes("--dry-run");

if (!title || !file) {
  console.error("Usage: publish-article.mjs --title <title> --file <markdown> [--space <id-or-name>] [--dry-run]");
  process.exit(1);
}
if (!token) {
  console.error("DOCMOST_HTTP_TOKEN is required");
  process.exit(1);
}

let nextId = 1;

function parseBody(text, contentType) {
  if (contentType.includes("event-stream")) {
    let last;
    for (const line of text.split(/\r?\n/)) {
      if (!line.startsWith("data:")) continue;
      try {
        const value = JSON.parse(line.slice(5).trim());
        if (value.result !== undefined || value.error !== undefined) last = value;
      } catch {
        // ignore keepalive frames
      }
    }
    return last;
  }
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

async function rpc(method, params, options = {}) {
  const headers = {
    "content-type": "application/json",
    accept: "application/json, text/event-stream",
    authorization: `Bearer ${token}`,
  };
  if (options.session) headers["mcp-session-id"] = options.session;
  const body = options.notify
    ? { jsonrpc: "2.0", method, params }
    : { jsonrpc: "2.0", id: nextId++, method, params };
  const response = await fetch(url, { method: "POST", headers, body: JSON.stringify(body) });
  const text = await response.text();
  const data = parseBody(text, response.headers.get("content-type") ?? "");
  if (!response.ok || data?.error) {
    throw new Error(`${method} failed: http=${response.status} ${data?.error?.message ?? text.slice(0, 200)}`);
  }
  return { data, session: response.headers.get("mcp-session-id") ?? options.session };
}

function dataOf(result) {
  const text = result?.content?.find((item) => item?.type === "text")?.text ?? "";
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

async function call(session, name, args) {
  const { data } = await rpc(
    "tools/call",
    { name, arguments: args },
    { session },
  );
  if (data.result?.isError) {
    throw new Error(`${name} failed: ${data.result.content?.find((i) => i?.type === "text")?.text ?? ""}`);
  }
  return dataOf(data.result);
}

const markdown = readFileSync(resolve(file), "utf8");

const init = await rpc("initialize", {
  protocolVersion: "2025-06-18",
  capabilities: {},
  clientInfo: { name: "docmost-publish-article", version: "1.0.0" },
});
const session = init.session;
if (!session) throw new Error("server did not issue a session id");
await rpc("notifications/initialized", {}, { session, notify: true });

try {
  const spaces = await call(session, "list_spaces", {});
  const spaceList = spaces?.items ?? spaces?.spaces ?? [];
  if (!Array.isArray(spaceList) || spaceList.length === 0) throw new Error("no spaces available");

  const target = spaceHint
    ? spaceList.find((s) => s.id === spaceHint || s.name === spaceHint || s.slug === spaceHint)
    : spaceList[0];
  if (!target) {
    throw new Error(`space not found: ${spaceHint}. Available: ${spaceList.map((s) => `${s.name}(${s.id})`).join(", ")}`);
  }
  console.log(`[info] target space: ${target.name} (${target.id})`);
  console.log(`[info] markdown bytes: ${Buffer.byteLength(markdown, "utf8")}`);

  if (dryRun) {
    console.log("[dry-run] no write performed");
  } else {
    const created = await call(session, "create_page", {
      space_id: target.id,
      title,
      markdown,
    });
    const pageId = created?.id ?? created?.page?.id;
    if (!pageId) throw new Error(`create_page returned no id: ${JSON.stringify(created).slice(0, 300)}`);
    console.log(`[ok] created page id=${pageId}`);

    const readBack = await call(session, "get_page", { page_id: pageId });
    const bodyChars = (readBack?.content ?? readBack?.markdown ?? "").length;
    console.log(`[ok] read back title=${readBack?.title ?? "(unknown)"} bodyChars=${bodyChars}`);
    const site = base.replace(/:\d+$/, ":3000");
    const slug = readBack?.slugId ?? pageId;
    const spaceSlug = readBack?.space?.slug;
    console.log(`[ok] page url: ${site}/p/${slug}`);
    if (spaceSlug) console.log(`[ok] space url: ${site}/s/${spaceSlug}/p/${slug}`);
  }
} finally {
  await fetch(url, {
    method: "DELETE",
    headers: { authorization: `Bearer ${token}`, "mcp-session-id": session },
  }).catch(() => {});
}
