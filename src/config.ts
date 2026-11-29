import { homedir } from "node:os";
import { join } from "node:path";
import { ConfigError } from "./errors.js";

export const TOOLSET_NAMES = [
  "pages",
  "spaces",
  "comments",
  "search",
  "workspace",
  "attachments",
  "labels",
  "members",
  "favorites",
  "admin",
] as const;
export type ToolsetName = (typeof TOOLSET_NAMES)[number];

export type TransportName = "stdio" | "http";

export type HttpConfig = {
  /** Interface to bind. Defaults to loopback so the MCP endpoint is not exposed by accident. */
  host: string;
  port: number;
  /** Path that serves MCP Streamable HTTP. Defaults to /mcp. */
  path: string;
  /** Optional Bearer token required on every request. */
  token?: string;
  /** Optional Host header allowlist (DNS rebinding protection). */
  allowedHosts?: string[];
  /** Reply with plain JSON instead of an SSE stream. Defaults to false. */
  jsonResponse: boolean;
  /** Upper bound on concurrent MCP sessions. Defaults to 50. */
  maxSessions: number;
  /** Idle session timeout in milliseconds. 0 disables expiry. Defaults to 30 minutes. */
  sessionTtlMs: number;
};

export const DEFAULT_HTTP_CONFIG: HttpConfig = {
  host: "127.0.0.1",
  port: 3001,
  path: "/mcp",
  jsonResponse: false,
  maxSessions: 50,
  sessionTtlMs: 30 * 60 * 1000,
};

/** Opt-out safety features borrowed from docmost-mcp-remote, kept lightweight. */
export type SafetyConfig = {
  /** Wrap page bodies/comments/snippets in an untrusted-content envelope. Default true. */
  untrustedWrap: boolean;
  /** Re-read the page after a body write and fail if the content did not persist. Default true. */
  verifyWrites: boolean;
  /** Report Markdown-only fields that are lost in format=markdown. Default true. */
  detectMarkdownLoss: boolean;
  /** Refuse a full replace if someone else saved within this window (ms). 0 disables. Default 60000. */
  busyWindowMs: number;
};

export const DEFAULT_SAFETY_CONFIG: SafetyConfig = {
  untrustedWrap: true,
  verifyWrites: true,
  detectMarkdownLoss: true,
  busyWindowMs: 60_000,
};

/** Direct/programmatic construction keeps legacy behaviour; the CLI opts in via loadConfig. */
export const PROGRAMMATIC_SAFETY_CONFIG: SafetyConfig = {
  untrustedWrap: false,
  verifyWrites: false,
  detectMarkdownLoss: false,
  busyWindowMs: 0,
};

export type DocmostConfig = {
  baseUrl: string;
  email?: string;
  password?: string;
  authToken?: string;
  sessionPath: string;
  readOnly: boolean;
  toolsets?: ToolsetName[];
  transport: TransportName;
  http: HttpConfig;
  /** Optional so programmatic callers keep working; loadConfig always fills it. */
  safety?: SafetyConfig;
};

function required(name: string): string {
  const value = process.env[name]?.trim();
  if (!value) {
    throw new ConfigError(`Missing required environment variable ${name}`);
  }
  return value;
}

function optional(name: string): string | undefined {
  const value = process.env[name]?.trim();
  return value ? value : undefined;
}

const TRUE_FLAGS = new Set(["1", "true", "yes", "on"]);
const FALSE_FLAGS = new Set(["0", "false", "no", "off"]);

function parseFlag(name: string, value: string | undefined, fallback?: boolean): boolean {
  const raw = value?.trim().toLowerCase();
  if (raw === undefined || raw === "") {
    if (fallback !== undefined) return fallback;
    throw new ConfigError(`Missing boolean environment variable ${name}`);
  }
  if (TRUE_FLAGS.has(raw)) return true;
  if (FALSE_FLAGS.has(raw)) return false;
  throw new ConfigError(
    `Invalid ${name}: ${value}. Expected 1/0, true/false, yes/no or on/off`,
  );
}

function optionalFlag(name: string): boolean {
  return parseFlag(name, process.env[name], false);
}

// Unset means every tool. Unknown names fail at startup instead of silently hiding tools.
function toolsets(): ToolsetName[] | undefined {
  const names = (optional("DOCMOST_TOOLSETS") ?? "")
    .split(",")
    .map((name) => name.trim().toLowerCase())
    .filter(Boolean);
  const unknown = names.filter((name) => !(TOOLSET_NAMES as readonly string[]).includes(name));
  if (unknown.length > 0) {
    throw new ConfigError(
      `Unknown DOCMOST_TOOLSETS: ${unknown.join(", ")}. Valid names: ${TOOLSET_NAMES.join(", ")}`,
    );
  }
  return names.length > 0 ? (names as ToolsetName[]) : undefined;
}

function transport(): TransportName {
  const value = (optional("DOCMOST_TRANSPORT") ?? "stdio").toLowerCase();
  if (value === "stdio") return "stdio";
  if (value === "http" || value === "streamable-http" || value === "streamable_http") {
    return "http";
  }
  throw new ConfigError(
    `Unknown DOCMOST_TRANSPORT: ${value}. Valid values: stdio, http`,
  );
}

function httpPort(): number {
  const raw = optional("DOCMOST_HTTP_PORT") ?? String(DEFAULT_HTTP_CONFIG.port);
  const port = Number(raw);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new ConfigError(`Invalid DOCMOST_HTTP_PORT: ${raw}. Expected an integer between 1 and 65535`);
  }
  return port;
}

function httpMaxSessions(): number {
  const raw = optional("DOCMOST_HTTP_MAX_SESSIONS") ?? String(DEFAULT_HTTP_CONFIG.maxSessions);
  const max = Number(raw);
  if (!Number.isInteger(max) || max < 1) {
    throw new ConfigError(`Invalid DOCMOST_HTTP_MAX_SESSIONS: ${raw}. Expected a positive integer`);
  }
  return max;
}

function httpSessionTtlMs(): number {
  const raw = optional("DOCMOST_HTTP_SESSION_TTL_MS") ?? String(DEFAULT_HTTP_CONFIG.sessionTtlMs);
  const ttl = Number(raw);
  if (!Number.isInteger(ttl) || ttl < 0) {
    throw new ConfigError(`Invalid DOCMOST_HTTP_SESSION_TTL_MS: ${raw}. Expected a non-negative integer`);
  }
  if (ttl > 0 && ttl < 1000) {
    throw new ConfigError(`Invalid DOCMOST_HTTP_SESSION_TTL_MS: ${raw}. Minimum is 1000ms`);
  }
  return ttl;
}

function httpPath(): string {
  const path = optional("DOCMOST_HTTP_PATH") ?? DEFAULT_HTTP_CONFIG.path;
  return path.startsWith("/") ? path : `/${path}`;
}

function boolEnv(name: string, fallback: boolean): boolean {
  return parseFlag(name, process.env[name], fallback);
}

function safetyConfig(): SafetyConfig {
  const busyRaw = optional("DOCMOST_BUSY_WINDOW_MS");
  const busyWindowMs = busyRaw === undefined ? DEFAULT_SAFETY_CONFIG.busyWindowMs : Number(busyRaw);
  if (!Number.isInteger(busyWindowMs) || busyWindowMs < 0) {
    throw new ConfigError(
      `Invalid DOCMOST_BUSY_WINDOW_MS: ${busyRaw}. Expected a non-negative integer`,
    );
  }
  return {
    untrustedWrap: boolEnv("DOCMOST_UNTRUSTED_WRAP", DEFAULT_SAFETY_CONFIG.untrustedWrap),
    verifyWrites: boolEnv("DOCMOST_VERIFY_WRITES", DEFAULT_SAFETY_CONFIG.verifyWrites),
    detectMarkdownLoss: boolEnv(
      "DOCMOST_DETECT_MARKDOWN_LOSS",
      DEFAULT_SAFETY_CONFIG.detectMarkdownLoss,
    ),
    busyWindowMs,
  };
}

function httpConfig(): HttpConfig {
  const allowedHosts = (optional("DOCMOST_HTTP_ALLOWED_HOSTS") ?? "")
    .split(",")
    .map((host) => host.trim().toLowerCase())
    .filter(Boolean);
  return {
    host: optional("DOCMOST_HTTP_HOST") ?? DEFAULT_HTTP_CONFIG.host,
    port: httpPort(),
    path: httpPath(),
    token: optional("DOCMOST_HTTP_TOKEN"),
    allowedHosts: allowedHosts.length > 0 ? allowedHosts : undefined,
    jsonResponse: optionalFlag("DOCMOST_HTTP_JSON_RESPONSE"),
    maxSessions: httpMaxSessions(),
    sessionTtlMs: httpSessionTtlMs(),
  };
}

export function loadConfig(): DocmostConfig {
  const rawUrl = required("DOCMOST_URL").replace(/\/+$/, "");
  const baseUrl = rawUrl.replace(/\/api$/i, "");
  const email = optional("DOCMOST_EMAIL");
  const password = optional("DOCMOST_PASSWORD");
  const authToken = optional("DOCMOST_AUTH_TOKEN");
  const mode = transport();

  if (!authToken && (!email || !password)) {
    throw new ConfigError(
      "Set DOCMOST_EMAIL and DOCMOST_PASSWORD, or DOCMOST_AUTH_TOKEN",
    );
  }

  return {
    baseUrl,
    email,
    password,
    authToken,
    sessionPath:
      optional("DOCMOST_SESSION_PATH") ??
      join(homedir(), ".docmost-mcp-server", "session.json"),
    readOnly: optionalFlag("DOCMOST_READ_ONLY"),
    toolsets: toolsets(),
    transport: mode,
    http: mode === "http" ? httpConfig() : { ...DEFAULT_HTTP_CONFIG },
    safety: safetyConfig(),
  };
}
