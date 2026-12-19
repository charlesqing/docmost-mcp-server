import assert from "node:assert/strict";
import test from "node:test";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { DocmostClient } from "./client.js";
import { registerAdminTools } from "./admin.js";
import type { Json } from "./util.js";

const UUID = "0192f1a2-3b4c-7d5e-8f60-123456789abc";

async function connected(respond: (path: string, body: any) => unknown) {
  const docmost = new DocmostClient({
    baseUrl: "http://docmost.test", authToken: "t", sessionPath: "unused", readOnly: false,
  });
  const calls: { path: string; body: any }[] = [];
  docmost.request = (async (path: string, body?: any) => {
    calls.push({ path, body });
    return respond(path, body);
  }) as DocmostClient["request"];
  const server = new McpServer({ name: "t", version: "0" });
  registerAdminTools(server, docmost);
  const [a, b] = InMemoryTransport.createLinkedPair();
  const client = new Client({ name: "t", version: "0" });
  await Promise.all([server.connect(a), client.connect(b)]);
  const call = async (name: string, args: Json) => {
    const r = (await client.callTool({ name, arguments: args })) as { isError?: boolean; content: { text: string }[] };
    const text = r.content[0]?.text ?? "";
    return { isError: r.isError, data: r.isError ? text : JSON.parse(text) };
  };
  return { call, calls };
}

test("eight admin tools are registered", async () => {
  const docmost = new DocmostClient({ baseUrl: "http://x", authToken: "t", sessionPath: "u", readOnly: false });
  const server = new McpServer({ name: "x", version: "0" });
  registerAdminTools(server, docmost);
  const [a, b] = InMemoryTransport.createLinkedPair();
  const c = new Client({ name: "x", version: "0" });
  await Promise.all([server.connect(a), c.connect(b)]);
  const names = (await c.listTools()).tools.map((t) => t.name).sort();
  assert.deepEqual(names, [
    "archive_space", "get_my_profile", "get_my_recent_pages",
    "list_trashed_spaces", "restore_space",
    "set_space_homepage", "unarchive_space", "update_my_profile",
  ]);
  await c.close();
});

test("archive/unarchive call the v0.98 endpoints", async () => {
  const { call, calls } = await connected(() => ({}));
  await call("archive_space", { space_id: UUID });
  assert.deepEqual(calls.find((c) => c.path === "/spaces/archive")?.body, { spaceId: UUID });
  await call("unarchive_space", { space_id: UUID });
  assert.deepEqual(calls.find((c) => c.path === "/spaces/unarchive")?.body, { spaceId: UUID });
});

test("restore_space calls the v0.98.1 endpoint and refuses slugs", async () => {
  const { call, calls } = await connected(() => ({}));
  const { data } = await call("restore_space", { space_id: UUID });
  assert.equal(data.restored, true);
  assert.deepEqual(calls.find((c) => c.path === "/spaces/restore")?.body, { spaceId: UUID });
  assert.match((await call("restore_space", { space_id: "a-slug" })).data, /space UUID/);
});

test("list_trashed_spaces reads /spaces/trash and returns compact items", async () => {
  const { call, calls } = await connected(() => ({
    items: [{ id: UUID, name: "Old", slug: "old", deletedAt: "2026-12-01", secret: "hidden" }],
    meta: { nextCursor: "c2" },
  }));
  const { data } = await call("list_trashed_spaces", { limit: 5 });
  assert.deepEqual(calls.find((c) => c.path === "/spaces/trash")?.body, { limit: 5, cursor: undefined });
  assert.equal(data.items.length, 1);
  assert.equal("secret" in data.items[0], false);
  assert.equal(data.meta.nextCursor, "c2");
});

test("set_space_homepage resolves the page then sets homePageId", async () => {
  const { call, calls } = await connected((path) =>
    path === "/pages/info" ? { id: UUID, slugId: "s", title: "T" }
      : { id: UUID, name: "S", slug: "s", homePageId: UUID });
  const { data } = await call("set_space_homepage", { space_id: UUID, page_id: "aSlug" });
  assert.equal(data.homePageId, UUID);
  assert.deepEqual(calls.find((c) => c.path === "/spaces/update")?.body, { spaceId: UUID, homePageId: UUID });
});

test("update_my_profile sends exact camelCase fields only for supplied args", async () => {
  const { call, calls } = await connected(() => ({ id: UUID, name: "n", locale: "zh-CN", pageEditMode: "edit" }));
  await call("update_my_profile", { locale: "zh-CN", page_edit_mode: "edit" });
  assert.deepEqual(calls.find((c) => c.path === "/users/update")?.body, {
    locale: "zh-CN", pageEditMode: "edit",
  });
});

test("update_my_profile refuses an empty change", async () => {
  const { call } = await connected(() => ({}));
  const { data } = await call("update_my_profile", {});
  assert.match(data, /at least one/);
});

test("get_my_profile reads users/me and picks visible fields", async () => {
  const { call } = await connected(() => ({
    user: { id: UUID, name: "admin", email: "a@b.c", secret: "hidden", locale: "en" },
  }));
  const { data } = await call("get_my_profile", {});
  assert.equal(data.name, "admin");
  assert.equal(data.locale, "en");
  assert.equal("secret" in data, false);
});

test("get_my_recent_pages resolves userId then calls recent-pages", async () => {
  const { call, calls } = await connected((path) =>
    path === "/users/me" ? { user: { id: UUID } }
      : { items: [{ id: UUID, title: "P", updatedAt: "u" }] });
  const { data } = await call("get_my_recent_pages", { limit: 5 });
  assert.equal(data.items.length, 1);
  assert.deepEqual(calls.find((c) => c.path === "/users/recent-pages")?.body, { userId: UUID, limit: 5 });
});
