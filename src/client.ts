import { readFile, realpath, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, isAbsolute, resolve, sep } from "node:path";
import { PROGRAMMATIC_SAFETY_CONFIG, type DocmostConfig, type SafetyConfig } from "./config.js";
import { ConfigError, DocmostError, VersionError } from "./errors.js";
import { detectMarkdownLosses } from "./safety.js";
import { PACKAGE_VERSION } from "./version.js";
import {
  applyEdits,
  asItems,
  compareSemver,
  decodeJwtExpiry,
  generatePosition,
  markdownToProseMirror,
  parseVersion,
  proseMirrorToMarkdown,
  readSession,
  type Json,
  type PageEdit,
  unwrap,
  writeSession,
} from "./util.js";

// v0.80.1 fixed CVE-2026-48073 (REST body write could silently succeed without persisting).
export const MIN_WRITE_VERSION = "0.80.1";
const MAX_UPLOAD_BYTES = 20 * 1024 * 1024;
const USER_AGENT = `docmost-mcp-server/${PACKAGE_VERSION}`;

// Every Docmost API call gets a deadline so a hung server cannot wedge the MCP
// session. Uploads and space exports get the long window. DOCMOST_API_TIMEOUT_MS
// overrides the short window (minimum 1000ms).
const DEFAULT_REQUEST_TIMEOUT_MS = 30_000;
const LONG_REQUEST_TIMEOUT_MS = 120_000;

function apiTimeoutMs(): number {
  const raw = process.env.DOCMOST_API_TIMEOUT_MS?.trim();
  if (!raw) return DEFAULT_REQUEST_TIMEOUT_MS;
  const value = Number(raw);
  if (!Number.isInteger(value) || value < 1000) {
    throw new ConfigError(
      `Invalid DOCMOST_API_TIMEOUT_MS: ${raw}. Expected an integer of at least 1000`,
    );
  }
  return value;
}

export type Pagination = {
  limit?: number;
  cursor?: string;
};

export class DocmostClient {
  private token: string | undefined;
  private versionProbe:
    | { probed: true; version?: string; error?: string }
    | { probed: false } = { probed: false };
  private writeChecked = false;
  private currentUserId: string | undefined;
  private readonly timeoutMs = apiTimeoutMs();
  // Memoized slug → UUID resolutions. Wiki slugs are stable, so caching them
  // removes a list/lookup round trip from every slug-based call. Bounded FIFO.
  private spaceSlugCache = new Map<string, string>();
  private pageSlugCache = new Map<string, string>();
  private markdownLossCache = new Map<string, string[]>();
  readonly safety: SafetyConfig;

  constructor(private readonly config: DocmostConfig) {
    this.token = config.authToken;
    this.safety = config.safety ?? PROGRAMMATIC_SAFETY_CONFIG;
  }

  apiUrl(path: string): string {
    const suffix = path.startsWith("/") ? path : `/${path}`;
    return `${this.config.baseUrl}/api${suffix}`;
  }

  // fetch with a hard deadline; a hung Docmost must fail the tool call, not wedge the session.
  private async fetchWithTimeout(url: string, init: RequestInit, timeoutMs: number, label: string): Promise<Response> {
    try {
      return await fetch(url, { ...init, signal: AbortSignal.timeout(timeoutMs) });
    } catch (error) {
      const name = error instanceof Error ? error.name : "";
      if (name === "TimeoutError" || name === "AbortError") {
        throw new DocmostError(`Docmost API request timed out after ${timeoutMs}ms (${label})`);
      }
      throw error;
    }
  }

  private cacheBounded(map: Map<string, string>, key: string, value: string): void {
    map.set(key, value);
    if (map.size > 500) {
      const oldest = map.keys().next().value;
      if (oldest !== undefined) map.delete(oldest);
    }
  }

  /**
   * Markdown-loss probe results, memoized per page revision ("<pageId>|<updatedAt>").
   * The probe fetches the whole page as JSON on top of the markdown read, so an
   * unchanged page should never pay that twice. `probe` supplies the JSON body;
   * errors propagate so the caller can decide to fail soft.
   */
  async markdownLosses(pageId: string, updatedAt: unknown, probe: () => Promise<Json>): Promise<string[]> {
    const key = `${pageId}|${String(updatedAt)}`;
    const cached = this.markdownLossCache.get(key);
    if (cached) {
      return cached;
    }
    const asJson = await probe();
    const raw = asJson.content;
    const doc = (typeof raw === "string" ? JSON.parse(raw) : raw) as Json;
    const losses = detectMarkdownLosses(doc);
    this.markdownLossCache.set(key, losses);
    if (this.markdownLossCache.size > 500) {
      const oldest = this.markdownLossCache.keys().next().value;
      if (oldest !== undefined) this.markdownLossCache.delete(oldest);
    }
    return losses;
  }

  async ensureSession(): Promise<void> {
    if (!this.token) {
      this.token = await readSession(this.config.sessionPath, this.config.baseUrl);
    }
    if (this.token) {
      return;
    }
    await this.login();
  }

  async login(): Promise<void> {
    if (!this.config.email || !this.config.password) {
      throw new ConfigError(
        "Saved session is missing or expired. Set DOCMOST_EMAIL and DOCMOST_PASSWORD, or a fresh DOCMOST_AUTH_TOKEN",
      );
    }

    const response = await this.fetchWithTimeout(
      this.apiUrl("/auth/login"),
      {
        method: "POST",
        headers: {
          "content-type": "application/json",
          accept: "application/json",
          "user-agent": USER_AGENT,
        },
        body: JSON.stringify({
          email: this.config.email,
          password: this.config.password,
        }),
      },
      DEFAULT_REQUEST_TIMEOUT_MS,
      "POST /auth/login",
    );

    const body = await this.parseBody(response);
    if (!response.ok) {
      throw this.toError("Login failed", response.status, body);
    }

    const payload = unwrap(body) as Json | undefined;
    if (payload && (payload.userHasMfa || payload.requiresMfaSetup)) {
      throw new ConfigError(
        "This account requires MFA. This MCP server cannot complete that flow. Sign in via the Docmost UI, copy the authToken cookie, and set DOCMOST_AUTH_TOKEN",
      );
    }

    const token = this.extractCookie(response, "authToken") ?? this.extractToken(body);
    if (!token) {
      throw new ConfigError("Login succeeded but no authToken cookie was returned");
    }

    this.token = token;
    await writeSession(this.config.sessionPath, {
      baseUrl: this.config.baseUrl,
      token,
      expiresAt: decodeJwtExpiry(token),
    });
  }

  async request<T = unknown>(
    path: string,
    body?: unknown,
    options: { retry?: boolean; raw?: boolean; timeoutMs?: number } = {},
  ): Promise<T> {
    await this.ensureSession();

    const response = await this.fetchWithTimeout(
      this.apiUrl(path),
      {
        method: "POST",
        headers: {
          "content-type": "application/json",
          accept: "application/json",
          "user-agent": USER_AGENT,
          cookie: `authToken=${this.token}`,
        },
        body: JSON.stringify(body ?? {}),
      },
      options.timeoutMs ?? this.timeoutMs,
      `POST ${path}`,
    );

    if (response.status === 401 && options.retry !== false) {
      this.token = undefined;
      await this.login();
      return this.request<T>(path, body, { ...options, retry: false });
    }

    if (options.raw) {
      if (!response.ok) {
        const errorBody = await this.parseBody(response);
        throw this.toError(`POST ${path} failed`, response.status, errorBody);
      }
      return response as T;
    }

    const payload = await this.parseBody(response);
    if (!response.ok) {
      throw this.toError(`POST ${path} failed`, response.status, payload);
    }
    return unwrap(payload) as T;
  }

  async multipart<T = unknown>(
    path: string,
    form: FormData,
    options: { retry?: boolean; timeoutMs?: number } = {},
  ): Promise<T> {
    await this.ensureSession();

    const response = await this.fetchWithTimeout(
      this.apiUrl(path),
      {
        method: "POST",
        headers: {
          accept: "application/json",
          "user-agent": USER_AGENT,
          cookie: `authToken=${this.token}`,
        },
        body: form,
      },
      options.timeoutMs ?? LONG_REQUEST_TIMEOUT_MS,
      `POST ${path}`,
    );

    if (response.status === 401 && options.retry !== false) {
      this.token = undefined;
      await this.login();
      return this.multipart<T>(path, form, { retry: false });
    }

    const payload = await this.parseBody(response);
    if (!response.ok) {
      throw this.toError(`POST ${path} failed`, response.status, payload);
    }
    return unwrap(payload) as T;
  }

  get readOnly(): boolean {
    return this.config.readOnly;
  }

  assertMutable(): void {
    if (this.config.readOnly) {
      throw new ConfigError(
        "DOCMOST_READ_ONLY is enabled. This MCP session can search and read, but cannot create, update, move, or delete wiki content.",
      );
    }
  }

  async getVersion(): Promise<string | undefined> {
    const probe = await this.probeVersion();
    return probe.version;
  }

  async probeVersion(): Promise<{ version?: string; error?: string }> {
    if (this.versionProbe.probed) {
      return this.versionProbe;
    }

    try {
      const response = await this.request<Response>("/version", {}, { raw: true });
      const payload = await this.parseBody(response);
      const version =
        parseVersion(unwrap(payload)) ??
        parseVersion(payload) ??
        parseVersionFromHeaders(response.headers);
      if (!version) {
        const preview =
          typeof payload === "string" ? payload.slice(0, 180) : JSON.stringify(payload)?.slice(0, 180);
        this.versionProbe = {
          probed: true,
          error: `POST /api/version returned no currentVersion (${preview || "empty body"})`,
        };
      } else {
        this.versionProbe = { probed: true, version };
      }
    } catch (error) {
      this.versionProbe = {
        probed: true,
        error: error instanceof Error ? error.message : String(error),
      };
    }
    return this.versionProbe;
  }

  async sessionInfo(): Promise<{
    docmostVersion: string | null;
    versionProbeError: string | null;
    readOnly: boolean;
    markdownWritesSupported: boolean | null;
  }> {
    const probe = await this.probeVersion();
    return {
      docmostVersion: probe.version ?? null,
      versionProbeError: probe.error ?? null,
      readOnly: this.config.readOnly,
      markdownWritesSupported: probe.version
        ? compareSemver(probe.version, MIN_WRITE_VERSION) >= 0
        : null,
    };
  }

  async assertWritable(): Promise<string | undefined> {
    this.assertMutable();
    if (this.writeChecked) {
      return this.versionProbe.probed ? this.versionProbe.version : undefined;
    }
    const probe = await this.probeVersion();
    this.writeChecked = true;
    if (probe.version && compareSemver(probe.version, MIN_WRITE_VERSION) < 0) {
      throw new VersionError(
        `Docmost ${probe.version} cannot persist page bodies over REST. Upgrade to v${MIN_WRITE_VERSION} or later. Title-only updates still work.`,
      );
    }
    return probe.version;
  }

  async confirmMarkdownWrite(page: unknown, sentMarkdown: string): Promise<void> {
    if (!page || typeof page !== "object") {
      return;
    }
    const content = (page as Json).content;
    if (content && typeof content === "object") {
      throw new VersionError(
        `The server ignored format=markdown and returned ProseMirror JSON. This Docmost build is too old for in-place Markdown writes. Upgrade to v${MIN_WRITE_VERSION}+`,
      );
    }
    if (typeof content === "string" && sentMarkdown.trim() && !content.trim()) {
      throw new DocmostError("Page update returned empty Markdown content");
    }
  }

  // Docmost v0.98+ marks locked pages and base (database) pages. Their bodies are
  // not ordinary ProseMirror documents, so a body write would fail or corrupt them.
  assertPageEditable(page: Json, pageId: string): void {
    if (page.isLocked === true) {
      throw new DocmostError(`Page ${pageId} is locked in Docmost. Unlock it in the UI before editing its body.`);
    }
    if (page.isBase === true) {
      throw new DocmostError(
        `Page ${pageId} is a Docmost base (database). Body edits are not supported; use the Docmost UI for base rows.`,
      );
    }
  }

  /** Cached id of the authenticated user, used for busy-page ownership checks. */
  async getCurrentUserId(): Promise<string | undefined> {
    if (this.currentUserId) return this.currentUserId;
    try {
      const me = (await this.request("/users/me", {})) as Json;
      const id = (me.user as Json | undefined)?.id ?? me.id;
      if (typeof id === "string") this.currentUserId = id;
    } catch {
      return undefined;
    }
    return this.currentUserId;
  }

  /**
   * Re-read a page after a body write and fail if the new content is missing.
   * Docmost builds with COLLAB_DISABLE_REDIS can return 200 without persisting.
   */
  async verifyBodyWrite(
    pageId: string,
    operation: "replace" | "append" | "prepend",
    expectedMarkdown: string,
  ): Promise<void> {
    if (!this.safety.verifyWrites || !expectedMarkdown.trim()) return;
    const probe = (await this.request("/pages/info", {
      pageId,
      format: "markdown",
    })) as Json;
    const actual = typeof probe.content === "string" ? probe.content : "";
    const expected = expectedMarkdown.trim();
    const ok = operation === "replace"
      ? actual.trim() === expected
      : actual.includes(expected);
    if (!ok) {
      throw new DocmostError(
        `Write to page ${pageId} returned success but the content did not persist as expected ` +
          `(operation=${operation}, expected ${expected.length} chars, got ${actual.trim().length} chars). ` +
          `The server may have COLLAB_DISABLE_REDIS enabled. Nothing is corrupted, but treat this write as failed. ` +
          `Set DOCMOST_VERIFY_WRITES=0 to disable this check.`,
      );
    }
  }

  // Read the page as ProseMirror JSON, apply every edit in memory, write once. Untouched nodes are sent back as read.
  async editPage(pageIdOrSlug: string, edits: PageEdit[], expectedUpdatedAt?: string): Promise<Json> {
    await this.assertWritable();
    const page = (await this.request("/pages/info", { pageId: pageIdOrSlug, format: "json" })) as Json;
    this.assertPageEditable(page, pageIdOrSlug);
    const raw = page.content;
    const doc = (typeof raw === "string" ? JSON.parse(raw) : raw) as Json | undefined;
    if (!doc || typeof doc !== "object" || typeof page.id !== "string") {
      throw new DocmostError(`Page not found or has no readable body: ${pageIdOrSlug}`);
    }
    if (expectedUpdatedAt && Date.parse(String(page.updatedAt)) !== Date.parse(expectedUpdatedAt)) {
      throw new DocmostError(
        `Page changed since ${expectedUpdatedAt} (now ${String(page.updatedAt)}). Nothing was written; read the page again and retry.`,
      );
    }
    const { doc: edited, applied } = applyEdits(doc, edits);
    return this.commitEdit(page.id, page.slugId, page.title, edited, applied);
  }

  /** Apply edits in memory and return the resulting Markdown without writing. */
  async dryRunEdit(pageIdOrSlug: string, edits: PageEdit[]): Promise<Json> {
    const page = (await this.request("/pages/info", { pageId: pageIdOrSlug, format: "json" })) as Json;
    this.assertPageEditable(page, pageIdOrSlug);
    const raw = page.content;
    const doc = (typeof raw === "string" ? JSON.parse(raw) : raw) as Json | undefined;
    if (!doc || typeof doc !== "object" || typeof page.id !== "string") {
      throw new DocmostError(`Page not found or has no readable body: ${pageIdOrSlug}`);
    }
    const { doc: edited, applied } = applyEdits(doc, edits);
    return {
      id: page.id,
      slugId: page.slugId,
      title: page.title,
      updatedAt: page.updatedAt,
      dry_run: true,
      edits: applied,
      markdown: proseMirrorToMarkdown(edited),
      note: "Preview only. Nothing was written; drop dry_run to apply.",
    };
  }

  private async commitEdit(
    pageId: string,
    slugId: unknown,
    title: unknown,
    edited: Json,
    applied: Json[],
  ): Promise<Json> {
    const updated = (await this.request("/pages/update", {
      pageId,
      content: edited,
      format: "json",
      operation: "replace",
    })) as Json;
    if (this.safety.verifyWrites) {
      const probe = (await this.request("/pages/info", { pageId, format: "json" })) as Json;
      const raw = probe.content;
      const readback = (typeof raw === "string" ? JSON.parse(raw) : raw) as Json;
      if (proseMirrorToMarkdown(readback) !== proseMirrorToMarkdown(edited)) {
        throw new DocmostError(
          `Edit to page ${pageId} returned success but the content did not persist as expected. ` +
            `The server may have COLLAB_DISABLE_REDIS enabled. Nothing is corrupted, but treat this edit as failed. ` +
            `Set DOCMOST_VERIFY_WRITES=0 to disable this check.`,
        );
      }
    }
    return { id: updated.id ?? pageId, slugId: updated.slugId ?? slugId, title: updated.title ?? title, updatedAt: updated.updatedAt, edits: applied };
  }

  async resolveSpaceId(spaceIdOrSlug: string): Promise<string> {
    if (isUuid(spaceIdOrSlug)) {
      return spaceIdOrSlug;
    }
    const cached = this.spaceSlugCache.get(spaceIdOrSlug);
    if (cached) {
      return cached;
    }
    // Page through every space so slugs beyond the first 100 still resolve.
    const listed: Json[] = [];
    let cursor: string | undefined;
    do {
      const result = asItems(await this.request("/spaces", { limit: 100, cursor }));
      listed.push(...(result.items as Json[]));
      const meta = result.meta ?? {};
      cursor =
        typeof meta.nextCursor === "string"
          ? meta.nextCursor
          : typeof meta.cursor === "string"
            ? meta.cursor
            : undefined;
      if (result.items.length === 0) break;
    } while (cursor);
    const match = listed.find((item) => {
      const space = item as Json;
      return space.slug === spaceIdOrSlug || space.id === spaceIdOrSlug;
    });
    if (!match) {
      throw new DocmostError(`Space not found: ${spaceIdOrSlug}`);
    }
    const id = String((match as Json).id);
    this.cacheBounded(this.spaceSlugCache, spaceIdOrSlug, id);
    const slug = (match as Json).slug;
    if (typeof slug === "string") {
      this.cacheBounded(this.spaceSlugCache, slug, id);
    }
    return id;
  }

  // Only /pages/info and /pages/update accept a slugId; every other page
  // endpoint expects the UUID, so resolve before calling them.
  async resolvePageId(pageIdOrSlug: string): Promise<string> {
    if (isUuid(pageIdOrSlug)) {
      return pageIdOrSlug;
    }
    const cached = this.pageSlugCache.get(pageIdOrSlug);
    if (cached) {
      return cached;
    }
    const page = (await this.request("/pages/info", { pageId: pageIdOrSlug })) as Json | undefined;
    if (!page || typeof page.id !== "string") {
      throw new DocmostError(`Page not found: ${pageIdOrSlug}`);
    }
    this.cacheBounded(this.pageSlugCache, pageIdOrSlug, page.id);
    if (typeof page.slugId === "string") {
      this.cacheBounded(this.pageSlugCache, page.slugId, page.id);
    }
    return page.id;
  }

  async computeMovePosition(input: {
    pageId: string;
    parentPageId?: string | null;
    position?: "first" | "last" | string;
    afterPageId?: string;
  }): Promise<string> {
    if (input.position && input.position !== "first" && input.position !== "last") {
      if (input.position.length < 5 || input.position.length > 12) {
        throw new DocmostError("position must be 5-12 characters, or first/last");
      }
      return input.position;
    }

    const siblings = asItems(
      await this.request("/pages/sidebar-pages", {
        pageId: input.parentPageId ?? undefined,
        spaceId: input.parentPageId ? undefined : ((await this.request("/pages/info", { pageId: input.pageId })) as Json).spaceId,
        limit: 100,
      }),
    ).items as Json[];

    const others = siblings.filter((page) => page.id !== input.pageId);
    if (input.afterPageId) {
      const index = others.findIndex((page) => page.id === input.afterPageId);
      const before = index >= 0 ? String(others[index]?.position ?? "") : undefined;
      const after = index >= 0 ? String(others[index + 1]?.position ?? "") : undefined;
      return generatePosition(before || null, after || null);
    }
    if (input.position === "first") {
      return generatePosition(null, others[0] ? String(others[0].position) : null);
    }
    const last = others[others.length - 1];
    return generatePosition(last ? String(last.position) : null, null);
  }

  commentContent(markdown: string): string {
    return JSON.stringify(markdownToProseMirror(markdown));
  }

  async uploadFile(pageId: string, filePath: string): Promise<unknown> {
    if (!isAbsolute(filePath)) {
      throw new DocmostError("file_path must be an absolute path");
    }
    const real = await realpath(filePath).catch(() => {
      throw new DocmostError(`File not found: ${filePath}`);
    });
    const roots = [resolve(process.cwd()), resolve(tmpdir())];
    if (!roots.some((root) => real === root || real.startsWith(root + sep))) {
      throw new DocmostError(
        "Refusing to upload files outside the server working directory or OS temp directory",
      );
    }
    const info = await stat(real);
    if (!info.isFile()) throw new DocmostError("file_path must point to a regular file");
    if (info.size > MAX_UPLOAD_BYTES) {
      throw new DocmostError("File exceeds the 20 MiB upload limit");
    }
    const bytes = await readFile(real);
    const fileName = basename(real);
    const form = new FormData();
    form.append("pageId", pageId);
    form.append(
      "file",
      new Blob([bytes]),
      fileName,
    );
    return this.multipart("/files/upload", form);
  }

  async importPage(input: {
    spaceId: string;
    title: string;
    markdown: string;
    parentPageId?: string;
  }): Promise<unknown> {
    const form = new FormData();
    form.append("spaceId", input.spaceId);
    if (input.parentPageId) {
      form.append("parentPageId", input.parentPageId);
    }
    const body = input.markdown.startsWith("#")
      ? input.markdown
      : `# ${input.title}\n\n${input.markdown}`;
    form.append(
      "file",
      new Blob([body], { type: "text/markdown" }),
      "import.md",
    );
    return this.multipart("/pages/import", form);
  }

  private extractCookie(response: Response, name: string): string | undefined {
    const headers = typeof response.headers.getSetCookie === "function"
      ? response.headers.getSetCookie()
      : [response.headers.get("set-cookie") ?? ""];
    for (const header of headers) {
      const match = header.match(new RegExp(`${name}=([^;]+)`));
      if (match?.[1]) {
        return match[1];
      }
    }
    return undefined;
  }

  private extractToken(body: unknown): string | undefined {
    const data = unwrap(body);
    if (!data || typeof data !== "object") {
      return undefined;
    }
    const record = data as Json;
    if (typeof record.authToken === "string") {
      return record.authToken;
    }
    if (typeof record.token === "string") {
      return record.token;
    }
    return undefined;
  }

  private async parseBody(response: Response): Promise<unknown> {
    const text = await response.text();
    if (!text) {
      return undefined;
    }
    try {
      return JSON.parse(text) as unknown;
    } catch {
      return text;
    }
  }

  private toError(prefix: string, status: number, body: unknown): DocmostError {
    const data = unwrap(body);
    const message =
      (data && typeof data === "object" && typeof (data as Json).message === "string"
        ? (data as Json).message
        : typeof data === "string"
          ? data
          : JSON.stringify(data ?? {})) ?? "";
    return new DocmostError(`${prefix} (${status})${message ? `: ${message}` : ""}`, status, body);
  }
}

function parseVersionFromHeaders(headers: Headers): string | undefined {
  for (const name of ["x-docmost-version", "x-app-version"]) {
    const value = headers.get(name)?.trim();
    if (value) {
      const parsed = parseVersion(value);
      if (parsed) {
        return parsed;
      }
    }
  }
  return undefined;
}

function isUuid(value: string): boolean {
  return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value);
}
