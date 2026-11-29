import assert from "node:assert/strict";
import { request as httpRequest } from "node:http";
import type { AddressInfo } from "node:net";
import { after, test } from "node:test";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import { DEFAULT_HTTP_CONFIG, loadConfig, type DocmostConfig } from "./config.js";
import { startHttpServer, type HttpServerHandle } from "./http.js";

const handles: HttpServerHandle[] = [];
after(async () => {
  for (const handle of handles.splice(0)) await handle.close();
});

function testConfig(overrides: Partial<DocmostConfig["http"]> = {}): DocmostConfig {
  return {
    baseUrl: "http://docmost.test",
    authToken: "t",
    sessionPath: "unused",
    readOnly: false,
    transport: "http",
    http: { ...DEFAULT_HTTP_CONFIG, port: 0, ...overrides },
  };
}

function stubServer(): McpServer {
  const server = new McpServer({ name: "stub", version: "1.0.0" });
  server.registerTool(
    "echo",
    { inputSchema: { text: z.string() } },
    async ({ text }) => ({ content: [{ type: "text" as const, text: String(text) }] }),
  );
  return server;
}

async function serve(overrides: Partial<DocmostConfig["http"]> = {}) {
  const handle = await startHttpServer(testConfig(overrides), () => stubServer());
  handles.push(handle);
  const address = handle.server.address() as AddressInfo;
  return { handle, url: `http://127.0.0.1:${address.port}` };
}

const initBody = JSON.stringify({
  jsonrpc: "2.0",
  id: 1,
  method: "initialize",
  params: {
    protocolVersion: "2025-06-18",
    capabilities: {},
    clientInfo: { name: "test", version: "1.0.0" },
  },
});

async function connect(url: string, token?: string) {
  const transport = new StreamableHTTPClientTransport(new URL(`${url}/mcp`), {
    requestInit: token ? { headers: { authorization: `Bearer ${token}` } } : undefined,
  });
  const client = new Client({ name: "test", version: "1.0.0" });
  await client.connect(transport);
  return { client, transport };
}

function rawStatus(url: string, headers: Record<string, string>): Promise<number> {
  return new Promise((resolve, reject) => {
    const req = httpRequest(url, { method: "GET", headers }, (res) => {
      res.resume();
      resolve(res.statusCode ?? 0);
    });
    req.on("error", reject);
    req.end();
  });
}

async function waitForSessions(handle: HttpServerHandle, expected: number): Promise<void> {
  for (let i = 0; i < 200 && handle.sessionCount() !== expected; i++) {
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

test("transport config defaults to stdio and validates http settings", () => {
  const keys = [
    "DOCMOST_URL", "DOCMOST_EMAIL", "DOCMOST_PASSWORD", "DOCMOST_AUTH_TOKEN",
    "DOCMOST_TRANSPORT", "DOCMOST_HTTP_PORT", "DOCMOST_HTTP_PATH", "DOCMOST_HTTP_HOST",
    "DOCMOST_HTTP_TOKEN", "DOCMOST_HTTP_JSON_RESPONSE", "DOCMOST_HTTP_MAX_SESSIONS",
    "DOCMOST_HTTP_ALLOWED_HOSTS", "DOCMOST_HTTP_SESSION_TTL_MS",
  ];
  const saved = Object.fromEntries(keys.map((key) => [key, process.env[key]]));
  try {
    process.env.DOCMOST_URL = "http://docmost.test";
    process.env.DOCMOST_AUTH_TOKEN = "token";
    for (const key of keys.slice(4)) delete process.env[key];

    assert.equal(loadConfig().transport, "stdio");
    assert.deepEqual(loadConfig().http, DEFAULT_HTTP_CONFIG);

    process.env.DOCMOST_TRANSPORT = "streamable-http";
    process.env.DOCMOST_HTTP_PORT = "4500";
    process.env.DOCMOST_HTTP_PATH = "mcp2";
    process.env.DOCMOST_HTTP_TOKEN = "secret";
    process.env.DOCMOST_HTTP_JSON_RESPONSE = "true";
    const config = loadConfig();
    assert.equal(config.transport, "http");
    assert.equal(config.http.port, 4500);
    assert.equal(config.http.path, "/mcp2");
    assert.equal(config.http.token, "secret");
    assert.equal(config.http.jsonResponse, true);

    process.env.DOCMOST_HTTP_PORT = "70000";
    assert.throws(() => loadConfig(), /Invalid DOCMOST_HTTP_PORT/);
    process.env.DOCMOST_HTTP_PORT = "4500";
    process.env.DOCMOST_TRANSPORT = "websocket";
    assert.throws(() => loadConfig(), /Unknown DOCMOST_TRANSPORT/);
  } finally {
    for (const key of keys) {
      if (saved[key] === undefined) delete process.env[key];
      else process.env[key] = saved[key];
    }
  }
});

test("boolean env vars reject typos instead of silently disabling safety", () => {
  const keys = ["DOCMOST_URL", "DOCMOST_AUTH_TOKEN", "DOCMOST_READ_ONLY", "DOCMOST_UNTRUSTED_WRAP"];
  const saved = Object.fromEntries(keys.map((key) => [key, process.env[key]]));
  try {
    process.env.DOCMOST_URL = "http://docmost.test";
    process.env.DOCMOST_AUTH_TOKEN = "token";
    process.env.DOCMOST_READ_ONLY = "ture";
    assert.throws(() => loadConfig(), /Invalid DOCMOST_READ_ONLY/);

    process.env.DOCMOST_READ_ONLY = "yes";
    assert.equal(loadConfig().readOnly, true);

    process.env.DOCMOST_READ_ONLY = "off";
    assert.equal(loadConfig().readOnly, false);

    process.env.DOCMOST_UNTRUSTED_WRAP = "0";
    assert.equal(loadConfig().safety?.untrustedWrap, false);
  } finally {
    for (const key of keys) {
      if (saved[key] === undefined) delete process.env[key];
      else process.env[key] = saved[key];
    }
  }
});

test("stateful session lifecycle: initialize, call tool, delete", async () => {
  const { handle, url } = await serve();
  assert.equal(handle.sessionCount(), 0);

  const { client, transport } = await connect(url);
  assert.equal(handle.sessionCount(), 1);
  assert.deepEqual((await client.listTools()).tools.map((tool) => tool.name), ["echo"]);

  const result = await client.callTool({ name: "echo", arguments: { text: "hello" } });
  assert.equal((result.content[0] as { text: string }).text, "hello");

  await transport.terminateSession();
  await client.close();
  await waitForSessions(handle, 0);
  assert.equal(handle.sessionCount(), 0);
});

test("Bearer token is required when configured", async () => {
  const { url } = await serve({ token: "secret" });
  const post = (authorization?: string) =>
    fetch(`${url}/mcp`, {
      method: "POST",
      headers: {
        "content-type": "application/json",
        ...(authorization ? { authorization } : {}),
      },
      body: initBody,
    });

  assert.equal((await fetch(`${url}/healthz`)).status, 200);
  assert.equal((await post()).status, 401);
  assert.equal((await post("Bearer wrong")).status, 401);

  const { client, transport } = await connect(url, "secret");
  assert.equal((await client.listTools()).tools.length, 1);
  await transport.terminateSession();
  await client.close();
});

test("Host allowlist, health check and invalid requests", async () => {
  const { url } = await serve({ allowedHosts: ["allowed.example"] });

  assert.equal((await fetch(`${url}/healthz`)).status, 403);
  // undici ignores a manually set Host header, so use the raw HTTP client.
  assert.equal(await rawStatus(`${url}/healthz`, { host: "allowed.example" }), 200);
  assert.equal(await rawStatus(`${url}/other`, { host: "allowed.example" }), 404);

  assert.equal(await rawStatus(`${url}/mcp`, { host: "allowed.example" }), 400);
});

test("session cap and oversized bodies are rejected", async () => {
  const { url } = await serve({ maxSessions: 1 });
  const { client: first } = await connect(url);
  assert.equal((await fetch(`${url}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: initBody,
  })).status, 503);
  await first.close();

  const oversized = await fetch(`${url}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ ...JSON.parse(initBody), padding: "x".repeat(4 * 1024 * 1024 + 1) }),
  });
  assert.equal(oversized.status, 413);
  assert.equal((await fetch(`${url}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: "{not json",
  })).status, 400);
});


test("idle sessions expire when a TTL is configured", async () => {
  const { handle, url } = await serve({ sessionTtlMs: 50 });
  const { client, transport } = await connect(url);
  assert.equal(handle.sessionCount(), 1);
  await waitForSessions(handle, 0);
  assert.equal(handle.sessionCount(), 0);
  await client.close();
  const stale = await fetch(url, {
    headers: { "mcp-session-id": String(transport.sessionId) },
  });
  assert.equal(stale.status, 404);
});
