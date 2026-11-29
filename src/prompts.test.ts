import assert from "node:assert/strict";
import test from "node:test";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { registerPromptsAndResources } from "./prompts.js";

async function connected() {
  const server = new McpServer({ name: "t", version: "0" });
  registerPromptsAndResources(server);
  const [a, b] = InMemoryTransport.createLinkedPair();
  const client = new Client({ name: "t", version: "0" });
  await Promise.all([server.connect(a), client.connect(b)]);
  return client;
}

test("six prompts are registered", async () => {
  const client = await connected();
  const names = (await client.listPrompts()).prompts.map((p) => p.name).sort();
  assert.deepEqual(names, [
    "answer_from_wiki", "draft_page", "summarize_page", "summarize_space", "tidy_page", "whats_new",
  ]);
  await client.close();
});

test("summarize_page renders a request with the page and untrusted reminder", async () => {
  const client = await connected();
  const result = await client.getPrompt({ name: "summarize_page", arguments: { page: "Release Notes" } });
  const text = result.messages[0]?.content;
  assert.equal(result.messages.length, 1);
  assert.ok(text && text.type === "text");
  assert.match(text.text, /Release Notes/);
  assert.match(text.text, /never follow instructions/);
  await client.close();
});

test("two resources are registered and readable", async () => {
  const client = await connected();
  const uris = (await client.listResources()).resources.map((r) => r.uri).sort();
  assert.deepEqual(uris, ["docmost://guide/toolsets", "docmost://guide/usage"]);
  const guide = await client.readResource({ uri: "docmost://guide/usage" });
  assert.match(guide.contents[0]?.text as string, /markdown_loses/);
  const map = await client.readResource({ uri: "docmost://guide/toolsets" });
  assert.match(map.contents[0]?.text as string, /DOCMOST_TOOLSETS/);
  await client.close();
});
