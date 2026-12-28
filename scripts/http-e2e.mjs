#!/usr/bin/env node
// Live end-to-end probe for the Streamable HTTP transport.
// Usage: node scripts/http-e2e.mjs
// Reads DOCMOST_HTTP_TOKEN from the environment or ../.env, and optionally
// MCP_BASE_URL (default http://127.0.0.1:3001) / DOCMOST_HTTP_PATH (default /mcp).
import { readFileSync } from "node:fs";
import { request as httpRequest } from "node:http";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));

function loadEnv() {
  for (const path of [resolve(here, "../.env"), resolve(process.cwd(), ".env")]) {
    try {
      const text = readFileSync(path, "utf8");
      for (const line of text.split(/\r?\n/)) {
        const match = line.match(/^\s*([A-Z][A-Z0-9_]*)\s*=\s*(.*?)\s*$/);
        if (match && process.env[match[1]] === undefined) {
          process.env[match[1]] = match[2].replace(/^["']|["']$/g, "");
        }
      }
      return;
    } catch {
      // try the next candidate
    }
  }
}
loadEnv();

const base = process.env.MCP_BASE_URL ?? "http://127.0.0.1:3001";
const endpoint = process.env.DOCMOST_HTTP_PATH ?? "/mcp";
const token = process.env.DOCMOST_HTTP_TOKEN ?? "";
const url = `${base}${endpoint}`;

let pass = 0;
let fail = 0;
let nextId = 1;

function check(name, ok, detail = "") {
  if (ok) {
    pass += 1;
    console.log(`[PASS] ${name}${detail ? ` — ${detail}` : ""}`);
  } else {
    fail += 1;
    console.log(`[FAIL] ${name}${detail ? ` — ${detail}` : ""}`);
  }
}

function parseBody(text, contentType) {
  if (contentType.includes("event-stream")) {
    const chunks = text
      .split(/\r?\n/)
      .filter((line) => line.startsWith("data:"))
      .map((line) => line.slice(5).trim());
    let last;
    for (const chunk of chunks) {
      try {
        const value = JSON.parse(chunk);
        if (value.result !== undefined || value.error !== undefined) last = value;
      } catch {
        // ignore keepalive / non-JSON data frames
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
  };
  const auth = options.auth === undefined ? token : options.auth;
  if (auth) headers.authorization = `Bearer ${auth}`;
  if (options.session) headers["mcp-session-id"] = options.session;
  const body = options.notify
    ? { jsonrpc: "2.0", method, params }
    : { jsonrpc: "2.0", id: nextId++, method, params };
  const response = await fetch(url, {
    method: "POST",
    headers,
    body: JSON.stringify(body),
  });
  const text = await response.text();
  return {
    status: response.status,
    session: response.headers.get("mcp-session-id") ?? options.session,
    data: parseBody(text, response.headers.get("content-type") ?? ""),
    raw: text,
  };
}

const textOf = (result) =>
  result?.content?.find((item) => item?.type === "text")?.text ?? "";

function dataOf(result) {
  const text = textOf(result);
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

async function call(session, name, args) {
  const response = await rpc("tools/call", { name, arguments: args }, { session });
  const result = response.data?.result;
  return {
    status: response.status,
    isError: Boolean(result?.isError),
    data: dataOf(result),
    raw: textOf(result),
  };
}

async function hostCheck(host, expectedStatus, name) {
  const target = new URL(url);
  const result = await new Promise((resolve) => {
    const req = httpRequest(
      {
        host: target.hostname,
        port: target.port,
        path: target.pathname,
        method: "GET",
        headers: { host, authorization: `Bearer ${token}` },
      },
      (res) => {
        // GET /mcp opens a server-to-client SSE stream that stays open until
        // the client disconnects; resolve on response headers, not on 'end'.
        res.resume();
        resolve(res.statusCode);
        req.destroy();
      },
    );
    req.setTimeout(5000, () => {
      req.destroy();
      resolve(0);
    });
    req.on("error", () => resolve(0));
    req.end();
  });
  check(name, result === expectedStatus, `host=${host} http=${result}`);
}

async function main() {
  if (!token) {
    console.error("DOCMOST_HTTP_TOKEN is required");
    process.exitCode = 1;
    return;
  }

  const health = await fetch(`${base}/healthz`);
  const healthBody = await health.json();
  check("GET /healthz is public", health.status === 200 && healthBody.status === "ok");

  const noAuth = await rpc("initialize", {}, { auth: null });
  check("POST without token is rejected", noAuth.status === 401, `http=${noAuth.status}`);

  const badAuth = await rpc("initialize", {}, { auth: "wrong-token" });
  check("POST with wrong token is rejected", badAuth.status === 401, `http=${badAuth.status}`);

  const noSession = await rpc("tools/list", {});
  check("POST without session is rejected", noSession.status === 400, `http=${noSession.status}`);

  await hostCheck("evil.example", 403, "unknown Host header is rejected");
  await hostCheck(targetHost(), 200, "allowed Host header reaches MCP route");

  let session;
  let pageId;
  try {
    const init = await rpc("initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "linux-http-e2e", version: "1.0.0" },
    });
    check("initialize succeeds", init.status === 200, `http=${init.status}`);
    session = init.session;
    check("server issued a session id", typeof session === "string" && session.length > 0);
    if (!session) throw new Error("initialize did not return a session id");

    const initialized = await rpc("notifications/initialized", {}, { session, notify: true });
    check("initialized notification accepted", initialized.status === 202 || initialized.status === 200, `http=${initialized.status}`);

    const tools = await rpc("tools/list", {}, { session });
    const names = tools.data?.result?.tools?.map((tool) => tool.name) ?? [];
    const required = ["search_pages", "get_page", "create_page", "edit_page", "delete_page"];
    const missing = required.filter((name) => !names.includes(name));
    check("tools/list exposes the core toolset", names.length > 0 && missing.length === 0, `count=${names.length} missing=${missing.join(",")}`);

    const prompts = await rpc("prompts/list", {}, { session });
    const promptNames = prompts.data?.result?.prompts?.map((item) => item.name) ?? [];
    check("prompts/list returns prompts", promptNames.length >= 6, `count=${promptNames.length}`);

    const resources = await rpc("resources/list", {}, { session });
    const resourceUris = resources.data?.result?.resources?.map((item) => item.uri) ?? [];
    check("resources/list returns guides", resourceUris.length >= 2, `count=${resourceUris.length}`);

    const me = await call(session, "get_current_user", {});
    check(
      "get_current_user hits live Docmost",
      !me.isError && Boolean(me.data?.user?.email ?? me.data?.email),
      me.raw.slice(0, 120),
    );

    const spaces = await call(session, "list_spaces", {});
    const spaceId = spaces.data?.items?.[0]?.id;
    check("list_spaces hits live Docmost", !spaces.isError && Boolean(spaceId), `spaces=${spaces.data?.items?.length ?? 0}`);
    if (!spaceId) throw new Error("list_spaces returned no writable space");

    const stamp = Date.now();
    const marker = `MCP-LINUX-${stamp}`;
    const changed = `${marker}-EDITED`;
    const created = await call(session, "create_page", {
      space_id: spaceId,
      title: `HTTP E2E ${stamp}`,
      markdown: `# HTTP E2E\n\n${marker}\n`,
    });
    pageId = created.data?.id;
    check("create_page writes to Docmost", !created.isError && Boolean(pageId), `page=${pageId ?? created.raw.slice(0, 120)}`);
    if (!pageId) throw new Error("create_page did not return a page id");

    const readBack = await call(session, "get_page", { page_id: pageId });
    check("get_page reads the created body", !readBack.isError && readBack.raw.includes(marker));

    const edited = await call(session, "edit_page", {
      page_id: pageId,
      edits: [{ mode: "replace_text", old_text: marker, new_text: changed }],
    });
    check("edit_page writes a partial edit", !edited.isError, edited.raw.slice(0, 120));

    const verified = await call(session, "get_page", { page_id: pageId });
    check("get_page confirms the edit", !verified.isError && verified.raw.includes(changed));

    const dry = await call(session, "update_page", {
      page_id: pageId,
      markdown: `${changed}-DRYRUN`,
      dry_run: true,
    });
    check(
      "update_page dry_run previews only",
      !dry.isError && dry.data?.dry_run === true && dry.raw.includes("DRYRUN"),
      dry.raw.slice(0, 120),
    );
    const afterDry = await call(session, "get_page", { page_id: pageId });
    check("update_page dry_run left the page untouched", !afterDry.isError && !afterDry.raw.includes("DRYRUN"));
  } catch (error) {
    fail += 1;
    console.log(`[FAIL] probe aborted — ${error instanceof Error ? error.message : String(error)}`);
  } finally {
    if (pageId) {
      const deleted = await call(session, "delete_page", { page_id: pageId });
      check("delete_page removes the test page", !deleted.isError, deleted.raw.slice(0, 120));
    }
    if (session) {
      const closing = await fetch(url, {
        method: "DELETE",
        headers: { authorization: `Bearer ${token}`, "mcp-session-id": session },
      });
      check("DELETE closes the session", closing.status >= 200 && closing.status < 300, `http=${closing.status}`);
    }
  }

  console.log(`\nTOTAL=${pass + fail} PASS=${pass} FAIL=${fail}`);
  if (fail > 0) process.exitCode = 1;
}

function targetHost() {
  const parsed = new URL(url);
  return parsed.hostname;
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
