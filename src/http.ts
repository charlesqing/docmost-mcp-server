import { randomUUID, timingSafeEqual } from "node:crypto";
import {
  createServer as createNodeServer,
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from "node:http";
import type { AddressInfo } from "node:net";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { StreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/streamableHttp.js";
import { isInitializeRequest } from "@modelcontextprotocol/sdk/types.js";
import type { DocmostConfig, HttpConfig } from "./config.js";
import { createServer } from "./server.js";

const MAX_BODY_BYTES = 4 * 1024 * 1024;
const SESSION_HEADER = "mcp-session-id";
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "::1", "[::1]"]);

type Session = {
  transport: StreamableHTTPServerTransport;
  server: McpServer;
  lastActive: number;
};
type ServerFactory = (config: DocmostConfig, sessionId: string) => McpServer;

export type HttpServerHandle = {
  server: Server;
  /** Close every MCP session first, then stop listening. */
  close: () => Promise<void>;
  sessionCount: () => number;
};

const log = (message: string): void => {
  process.stderr.write(`[docmost-mcp] ${message}\n`);
};

function sendJsonRpcError(res: ServerResponse, status: number, code: number, message: string): void {
  if (res.headersSent) return;
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify({ jsonrpc: "2.0", error: { code, message }, id: null }));
}

/** Constant-time comparison; an absent or malformed header is always rejected. */
function authorized(req: IncomingMessage, http: HttpConfig): boolean {
  if (!http.token) return true;
  const header = req.headers.authorization;
  if (typeof header !== "string") return false;
  const match = /^Bearer\s+(\S+)$/i.exec(header);
  if (!match) return false;
  const provided = Buffer.from(match[1]);
  const expected = Buffer.from(http.token);
  return provided.length === expected.length && timingSafeEqual(provided, expected);
}

function hostAllowed(req: IncomingMessage, http: HttpConfig): boolean {
  if (!http.allowedHosts?.length) return true;
  const host = (req.headers.host ?? "").toLowerCase();
  let hostname = host;
  try {
    hostname = new URL(`http://${host}`).hostname;
  } catch {
    hostname = host.replace(/:\d+$/, "");
  }
  return http.allowedHosts.includes(host) || http.allowedHosts.includes(hostname);
}

type BodyResult = { ok: true; body: unknown } | { ok: false };

/** Buffer and parse the POST body so we can detect initialize requests before routing. */
function readBody(req: IncomingMessage, res: ServerResponse): Promise<BodyResult> {
  return new Promise((resolve) => {
    const chunks: Buffer[] = [];
    let size = 0;
    let oversized = false;

    req.on("data", (chunk: Buffer) => {
      if (oversized) return;
      size += chunk.length;
      if (size > MAX_BODY_BYTES) {
        oversized = true;
        res.setHeader("Connection", "close");
        sendJsonRpcError(res, 413, -32600, "Request body too large");
        req.destroy();
        resolve({ ok: false });
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      if (oversized) return;
      const raw = Buffer.concat(chunks).toString("utf8");
      if (!raw) {
        resolve({ ok: true, body: undefined });
        return;
      }
      try {
        resolve({ ok: true, body: JSON.parse(raw) });
      } catch {
        sendJsonRpcError(res, 400, -32700, "Parse error: invalid JSON");
        resolve({ ok: false });
      }
    });
    req.on("error", () => {
      if (!oversized) resolve({ ok: false });
    });
  });
}

function sessionIdFrom(req: IncomingMessage): string | undefined {
  const value = req.headers[SESSION_HEADER];
  return Array.isArray(value) ? value[0] : value;
}

/**
 * Start a Streamable HTTP endpoint using one isolated MCP server per session.
 * The transport is stateful (server-generated session id) so each client keeps
 * its own DocmostClient JWT cache and version probe.
 */
export async function startHttpServer(
  config: DocmostConfig,
  makeServer: ServerFactory = (cfg) => createServer(cfg),
): Promise<HttpServerHandle> {
  const http = config.http;
  const sessions = new Map<string, Session>();
  // Reserve a slot before the async handshake so concurrent initializes cannot
  // all pass the cap check and then exceed it.
  let inFlight = 0;

  const createSession = async (
    req: IncomingMessage,
    res: ServerResponse,
    body: unknown,
  ): Promise<void> => {
    if (sessions.size + inFlight >= http.maxSessions) {
      sendJsonRpcError(res, 503, -32000, "Too many open sessions");
      return;
    }
    inFlight += 1;
    try {
      const sessionId = randomUUID();
      const server = makeServer(config, sessionId);
      const transport = new StreamableHTTPServerTransport({
        sessionIdGenerator: () => sessionId,
        enableJsonResponse: http.jsonResponse,
        onsessioninitialized: (id) => {
          sessions.set(id, { server, transport, lastActive: Date.now() });
        },
        onsessionclosed: (id) => {
          sessions.delete(id);
          void server.close().catch(() => {});
        },
      });
      transport.onclose = () => {
        if (transport.sessionId) sessions.delete(transport.sessionId);
      };

      try {
        await server.connect(transport);
        await transport.handleRequest(req, res, body);
      } catch (error) {
        sessions.delete(sessionId);
        await server.close().catch(() => {});
        throw error;
      }
    } finally {
      inFlight -= 1;
    }
  };

  const handler = async (req: IncomingMessage, res: ServerResponse): Promise<void> => {
    let pathname: string;
    try {
      pathname = new URL(req.url ?? "/", "http://localhost").pathname;
    } catch {
      pathname = "/";
    }

    if (!hostAllowed(req, http)) {
      sendJsonRpcError(res, 403, -32000, "Forbidden Host header");
      return;
    }

    // Liveness probe is deliberately unauthenticated so load balancers can use it.
    if (req.method === "GET" && pathname === "/healthz") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ status: "ok", sessions: sessions.size }));
      return;
    }

    if (!authorized(req, http)) {
      res.writeHead(401, {
        "content-type": "application/json",
        "www-authenticate": 'Bearer realm="docmost-mcp-server"',
      });
      res.end(JSON.stringify({ jsonrpc: "2.0", error: { code: -32001, message: "Unauthorized" }, id: null }));
      return;
    }

    if (pathname !== http.path) {
      sendJsonRpcError(res, 404, -32000, "Not found");
      return;
    }

    const sessionId = sessionIdFrom(req);

    if (req.method === "POST") {
      const parsed = await readBody(req, res);
      if (!parsed.ok) return;

      const session = sessionId ? sessions.get(sessionId) : undefined;
      if (session) {
        session.lastActive = Date.now();
        await session.transport.handleRequest(req, res, parsed.body);
        return;
      }
      if (sessionId) {
        sendJsonRpcError(res, 404, -32001, "Session not found");
        return;
      }
      if (!isInitializeRequest(parsed.body)) {
        sendJsonRpcError(res, 400, -32000, "Bad Request: No valid session ID provided");
        return;
      }
      await createSession(req, res, parsed.body);
      return;
    }

    if (req.method === "GET" || req.method === "DELETE") {
      if (!sessionId) {
        sendJsonRpcError(res, 400, -32000, "Missing session ID");
        return;
      }
      const session = sessions.get(sessionId);
      if (!session) {
        sendJsonRpcError(res, 404, -32001, "Session not found");
        return;
      }
      session.lastActive = Date.now();
      await session.transport.handleRequest(req, res);
      return;
    }

    sendJsonRpcError(res, 405, -32000, "Method not allowed");
  };

  const nodeServer = createNodeServer((req, res) => {
    void handler(req, res).catch((error: unknown) => {
      log(`request failed: ${error instanceof Error ? error.message : String(error)}`);
      sendJsonRpcError(res, 500, -32603, "Internal server error");
    });
  });

  await new Promise<void>((resolve, reject) => {
    nodeServer.once("error", reject);
    nodeServer.listen(http.port, http.host, () => {
      nodeServer.off("error", reject);
      resolve();
    });
  });

  // Idle sessions hold an MCP server and a Docmost JWT cache; reclaim them.
  const sweepTimer = http.sessionTtlMs > 0
    ? setInterval(() => {
        const cutoff = Date.now() - http.sessionTtlMs;
        for (const [id, session] of sessions) {
          if (session.lastActive < cutoff) {
            sessions.delete(id);
            void session.server.close().catch(() => {});
            log(`session ${id} expired after ${http.sessionTtlMs}ms idle`);
          }
        }
      }, Math.max(1000, Math.min(http.sessionTtlMs, 60_000)))
    : undefined;
  sweepTimer?.unref();

  const address = nodeServer.address() as AddressInfo;
  log(`Streamable HTTP listening on http://${http.host}:${address.port}${http.path}`);
  if (!http.token && !LOOPBACK_HOSTS.has(http.host)) {
    log("WARNING: listening on a non-loopback interface without DOCMOST_HTTP_TOKEN; anyone who can reach this port can use your Docmost credentials.");
  }

  return {
    server: nodeServer,
    sessionCount: () => sessions.size,
    close: async () => {
      if (sweepTimer) clearInterval(sweepTimer);
      const active = [...sessions.values()];
      sessions.clear();
      await Promise.all(active.map(({ server }) => server.close().catch(() => {})));
      await new Promise<void>((resolve) => nodeServer.close(() => resolve()));
    },
  };
}
