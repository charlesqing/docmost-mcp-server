# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.2.8] - 2026-12-31

### Fixed

- **`DOCMOST_ACCOUNTS` name validation.** Account names land in log lines and the per-account session cache file (`session-<name>.json`), so a name containing `/`, `\`, a dot-only segment or control characters would silently corrupt the session cache location. Startup now fails with a clear config error. Non-ASCII names (e.g. Chinese remarks like `张三`) are explicitly supported — account selection is by token, never by name.

## [0.2.7] - 2026-12-31

### Added

- **Multiple Docmost accounts behind one HTTP endpoint** (`DOCMOST_ACCOUNTS`). A JSON array of extra identities, each with its own gateway Bearer token plus Docmost credentials (`email`+`password` or `auth_token`). Every request selects the account client by its `Authorization: Bearer` token (constant-time compared); pages created under an account's token are authored by that Docmost user — the practical workaround for acting on behalf of another user, since upstream has no admin impersonation. Each account runs a fully isolated client (login session cached at `session-<name>.json`, version-probe cache, busy-window, write verification) and gets its own background startup probe. Requires `DOCMOST_TRANSPORT=http` and `DOCMOST_HTTP_TOKEN`; stdio keeps serving the single default account, and existing single-account configs are unchanged.

## [0.2.6] - 2026-12-21

### Fixed

- **Startup probe no longer delays listening.** The probe (`POST /api/version`, 5s budget) previously ran synchronously before the transport started, so a Docmost whose `/api/version` endpoint hangs added ~5s of downtime to every restart. It now runs in the background; the server listens immediately and the probe result (success or failure) is cached as before.
- **Probe budget now matches the configured API timeout.** Self-hosted Docmost answers `POST /api/version` in ~5s even with a valid token (verified on 0.98.1: 200 in 5.01s), so the fixed 5s probe budget failed on every boot. The budget is now `DOCMOST_API_TIMEOUT_MS` (default 30s). The probe runs in the background, so the larger budget costs nothing — listening is never delayed.
- **Probe timeout error text is honest now.** When the caller context (the probe budget) expired first, the error quoted the 30s client timeout (`timed out after 30000ms`) that never applied. It now reports `canceled by caller context deadline`, and the per-request client timeout still reports its own deadline correctly.
- `ProbeVersion` and `AssertWritable` are mutex-guarded so the background startup goroutine and live tool calls cannot race or fire duplicate probes.

### Added

- `DOCMOST_PROBE_OFF=true` skips the startup probe entirely — for deployments (e.g. older Docmost releases) where `POST /api/version` never responds.
- **macOS release builds**: CI now attaches `darwin-amd64` and `darwin-arm64` tar.gz archives (binary + `.env.example` + systemd example unit) to every release.
- Docs: both READMEs document the `deploy/zabbix/` Zabbix 7.0 template (base items, LLD rules, naming/units/tags, import, prototype-cascade caveat) and the darwin release artifacts; the environment-variable tables are now identical across languages.

## [0.2.5] - 2026-12-20

### Added

- **`*_duration_seconds_avg` gauges** in `/metrics`: `docmost_mcp_http_duration_seconds_avg{path}` and `docmost_mcp_tool_duration_seconds_avg{tool}` are derived from the existing sum/count summaries at render time (no extra state), using the same naming and HELP text as openobserve-mcp-server. A Zabbix item can now read the mean from a single sample instead of dividing `sum/count` itself.
- **`deploy/zabbix/` template v2/v3**, rewritten to mirror openobserve-mcp-server's monitoring surface end to end:
  - item naming: `Docmost MCP: Healthz` / `Docmost MCP: Metrics raw` / `Docmost MCP: Metrics JSON`, discovered items `Docmost MCP [{#PATH}]: HTTP {#STATUS} requests`, `Docmost MCP [{#PATH}]: HTTP latency (avg)`, `Docmost MCP [{#PATH}]: HTTP 5xx requests`, and the tool series `Docmost MCP [{#TOOL}]: Tool calls ({#STATUS})` / `Tool errors` / `Tool busy time` / `Tool latency (avg)`;
  - units: request-rate items use `!r/s` (no K/M/G scaling), latency items store raw seconds with `units=ms` so Zabbix displays milliseconds, matching openobserve;
  - 5xx is now discovered per path (JS aggregation over `docmost_mcp_http_requests_total{status="5xx"}` per route) instead of one global item;
  - history 31d / trends 365d on numeric items; template-level tags `class: application`, `target: docmost-mcp`.

### Changed

- Zabbix keys updated to match (`docmost.mcp.http.requests[{#PATH},{#STATUS}]`, `docmost.mcp.tool.errors[{#TOOL}]`, ...); the tool-error trigger prototype follows the new key.

## [0.2.4] - 2026-12-20

### Added

- **`/metrics` endpoint** (Streamable HTTP mode): dependency-free Prometheus text exposition — `docmost_mcp_tool_calls_total{tool,status}`, `docmost_mcp_tool_duration_seconds{tool}`, `docmost_mcp_http_requests_total{path,status}` — ready for Prometheus/Zabbix scraping. On by default; honours the Host allowlist like `/healthz`; unknown paths collapse to `/other` so scanner noise cannot grow the series; disable with `DOCMOST_HTTP_METRICS_OFF=true`.
- **Startup probe**: a best-effort reachability/credentials check against Docmost at boot (reuses the lazy version probe, stderr only, never fatal) so misconfigured URLs or credentials surface immediately.
- **Response body caps**: JSON/API responses are capped at 32 MiB and export downloads at 512 MiB (`LimitReader` + explicit error) so a misbehaving backend or runaway export cannot OOM the process.

### Changed

- `deploy/docmost-mcp-server.service` moved from full namespace sandbox to **light hardening**: `ProtectSystem=strict`, `ProtectHome=true` and `PrivateTmp=true` are removed; the dedicated `docmost-mcp` user, `NoNewPrivileges=true`, `UMask=0077` and `StateDirectory` stay. Rationale: the namespace sandbox made `export_page`/`export_space`/`upload_attachment` effectively unusable under systemd (read-only rootfs, private tmp), and its documented workaround (pointing `output_path` at `/var/lib/docmost-mcp/`) was rejected by the app-level export confinement anyway. The non-root service user remains the security boundary. This corrects the `/var/lib/docmost-mcp` advice in the 0.2.3 notes below.

## [0.2.3] - 2026-12-19

### Changed

- `deploy/docmost-mcp.service` renamed to **`deploy/docmost-mcp-server.service`** and rewritten with full sandbox hardening (matching the openobserve-mcp-server unit): dedicated `docmost-mcp` user, `NoNewPrivileges=true`, `ProtectSystem=strict`, `ProtectHome=true`, `PrivateTmp=true`, `UMask=0077`, `StateDirectory=docmost-mcp` holding the session cache via `DOCMOST_SESSION_PATH=/var/lib/docmost-mcp/session.json` (ProtectHome makes `$HOME` unwritable). The unit no longer runs as root. Note: the sandbox also confines `export_page`/`export_space` output — point `output_path` at `/var/lib/docmost-mcp/` or relax the directives.

### Fixed

- `.env.example` no longer ships an **active** `DOCMOST_TRANSPORT=http` block: copying it to `.env` silently switched the binary from stdio to an HTTP listener on port 3001 with a public placeholder token. The HTTP block is now commented out — stdio is the default experience, HTTP stays a deliberate opt-in. (Releases up to v0.2.2 ship the old example; comment out or remove the `DOCMOST_TRANSPORT` block after `cp .env.example .env`.)

### Added

- **Windows install docs**: README (both languages) and the site now cover the `windows-amd64.zip` — download, `Expand-Archive`, `.env` setup, stdio/HTTP start, Defender note, and exe paths (escaped backslashes) in Cursor/Claude client configs.

## [0.2.2] - 2026-12-19

### Added

- The binary now **loads a dotenv file at startup**: `.env` in the working directory (copy of the shipped `.env.example`), falling back to `.env.local`, or an explicit path via `DOCMOST_CONFIG_FILE`. Real environment variables always take precedence, so systemd `EnvironmentFile=` and container env keep working. Malformed dotenv lines are skipped, never fatal.
- `.github/workflows/release.yml`: pushing a `v*` tag now builds and publishes release archives automatically (tests first, then linux amd64/arm64 tarballs and a windows zip, each containing the binary + `.env.example` + the systemd unit) — previously releases were assembled by hand.
- `.github/workflows/pages.yml`: the GitHub Pages site deploys automatically on `docs/**` changes.

## [0.2.1] - 2026-12-19

### Fixed (full-code review)

- `DOCMOST_HTTP_JSON_RESPONSE=true` is now actually wired to the transport (`WithDisableStreaming`); previously the variable was parsed but had no effect.
- The session gate now runs **behind** Bearer auth, so an unauthenticated `DELETE /mcp` can no longer free gate slots or probe the 503 state.
- Session-cap accounting reserves a slot when an `initialize` arrives and confirms it on a 2xx handshake, so concurrent initializes cannot overrun `maxSessions` (matching the documented guarantee).
- `GET /healthz` now reports the live session count: `{"status":"ok","sessions":N}` (matching the README).
- `core.commitEdit` no longer panics on a non-object verification response (safe type assertion).
- Removed a stale version reference and a dead unused-import workaround.

### Tests

- New regression cases: gate-behind-auth session lifecycle, concurrent-initialize cap enforcement, healthz session count. Suite grows to 109 tests.

## [0.2.0] - 2026-12-19

### Changed

- **The Go implementation is now the only implementation.** `go/{cmd,internal,go.mod,go.sum}` moved to the repository root (module path `github.com/charlesqing/docmost-mcp-server`), and the TypeScript implementation (`src/`, `package.json`, `tsconfig.json`, `npm` tooling) was removed — install and deploy are now a single static binary with no Node runtime. The TS sources remain reachable in git history; the port plan is documented in `docs/go-rewrite-plan.md`.
- Client-side Node utilities that talk to the MCP HTTP endpoint are kept: `scripts/publish-article.mjs` and `scripts/http-e2e.mjs` work unchanged against the Go binary.
- `deploy/docmost-mcp.service` now execs `/opt/docmost-mcp/docmost-mcp-server` instead of a Node process.
- README rewritten for the Go build (`go build ./cmd/docmost-mcp-server`), cross-compilation and binary-based MCP client configs.
- **Release artifacts renamed**: tarballs are `docmost-mcp-server-vX.Y.Z-linux-{amd64,arm64}.tar.gz`, containing the `docmost-mcp-server` binary; the HTTP log prefix is `[docmost-mcp-server]`.

### Fixed (Go port, found during the test-parity audit)

- `util.ApplyEdits` no longer re-panics from its `recover` path (named return value).
- `util.Items` serializes as `{"items":[…],"meta":…}` (was missing JSON tags).
- The HTTP session cap (`DOCMOST_HTTP_MAX_SESSIONS`) is now enforced by a session-gate middleware: full at `initialize` returns a JSON-RPC 503 error; explicit `DELETE /mcp` frees the slot.
- `search_pages` enforces the `offset ≤ 200` server bound locally.
- `export_page` / `export_space` validate `output_path` before issuing the export request.
- `/healthz` is now behind the same Host allowlist as `/mcp` (still unauthenticated).

## [0.1.2] - 2026-12-19

### Verified compatibility

- Upgraded the live test instance to **Docmost v0.98.1 CE** and re-ran the 22-check Streamable HTTP probe: **22/22 pass**, including 56 pre-existing tools, `edit_page` write-back, dry-run and session lifecycle. The two new tools below were probed separately against the same instance.

### Added

- **`restore_space`** and **`list_trashed_spaces`** (admin toolset) for the v0.98.1 space-trash endpoints (`POST /spaces/restore`, `POST /spaces/trash`). Trashed spaces must be addressed by UUID; the list tool returns id/name/slug/deletedAt/permissions with pagination. Workspace admin rights are required by the server.
- **`search_pages` gains `verified_only`** (v0.98.1+). The filter is Enterprise-only, so Community Edition now returns a clear license error instead of a raw HTTP 403. `offset` is capped at 200 to match the server's new bound.

### Changed

- **`markdown_loses` now flags Docmost v0.98.1 block types**: `linkCard`, `linkMention`, `recentlyUpdated` and `pagesByLabel` — their content is dropped by the Markdown view, so agents are told to switch to `format: "json"`.
- **`delete_space` description** now states that v0.98.1+ moves the space to trash (restorable) rather than deleting permanently.
- README, docs site and SPEC now list v0.98.1 as the latest verified target and 58 tools.

## [0.1.1] - 2026-12-04

### Security

- **`export_page`/`export_space` confine `output_path` to the working/temp roots.** The export write previously accepted any absolute path; now it applies the same checks as `upload_attachment`: absolute path required, symlink targets resolved and refused outside the server working directory or OS temp directory. Page content can carry injection instructions, so a caller-supplied path must never reach arbitrary files.
- **Heading sections get the untrusted-content envelope.** `get_page` with `heading` returned raw Markdown without the `<docmost-untrusted-content>` wrapper that full bodies, comments and search snippets already carry. The section is page content and is now wrapped too (`outline` output has no body text and stays unwrapped).
- **Every Docmost API call now has a deadline.** Requests previously had no timeout, so a hung Docmost would wedge the MCP session indefinitely. Reads/writes time out after 30s, uploads and exports after 120s; `DOCMOST_API_TIMEOUT_MS` overrides the short window (minimum 1000ms). Timeouts surface as a clear `Docmost API request timed out` error instead of a silent hang.

### Changed

- **Version reported from one source.** The MCP handshake version and the `User-Agent` now come from `package.json` (new `src/version.ts`); they previously hardcoded a stale `1.1.0` while the package was `0.1.0`.

### Performance

- `outline()` is now single-pass: each block renders once and heading offsets are prefix-summed (previously every heading re-rendered the whole page, O(n²) on large pages).
- The `markdown_loses` probe on `get_page` is memoized per page revision (`<pageId>|<updatedAt>`), so re-reading an unchanged page no longer doubles its transfer.
- Slug resolutions are cached (`resolveSpaceId`/`resolvePageId`), removing a lookup round trip from every slug-based call, and `resolveSpaceId` now paginates through all spaces so slugs beyond the first 100 resolve correctly.
- `check_space_health` body fetches and `get_page_tree` subtree walks run through a bounded concurrency pool (8) instead of one request at a time.
- `.env.example` now lists all documented environment variables, including the advanced ones (`DOCMOST_READ_ONLY`, `DOCMOST_SESSION_PATH`, `DOCMOST_BUSY_WINDOW_MS`, `DOCMOST_HTTP_JSON_RESPONSE`, `DOCMOST_HTTP_MAX_SESSIONS`, `DOCMOST_HTTP_SESSION_TTL_MS`, `DOCMOST_AUTH_TOKEN`, `DOCMOST_API_TIMEOUT_MS`).

## [0.1.0] - 2026-11-29

### Fork notice
- This repository is a fork of [dilruwanm/docmost-community-mcp](https://github.com/dilruwanm/docmost-community-mcp). Package name, binary, MCP server name, HTTP realm, session-cache path and repository URLs are now `docmost-mcp-server` / `charlesqing`. Historical links below still point to the upstream repository where the changes originated.

### Added
- `scripts/http-e2e.mjs`: reusable live probe for the HTTP transport (health, auth, Host allowlist, session lifecycle, tools/prompts/resources, and a full page create/read/edit/dry-run/delete cycle against a real Docmost instance).
- **Safety features** (inspired by docmost-mcp-remote, zero new dependencies, all on by default; opt out with env vars):
  - Untrusted-content envelope around page bodies, comments and search snippets, with tag escaping and control-character stripping on labels (`DOCMOST_UNTRUSTED_WRAP`).
  - Write verification by re-reading after every body write, catching Docmost builds that accept a write without persisting it (`DOCMOST_VERIFY_WRITES`).
  - `markdown_loses` on `get_page`, listing structures the Markdown view dropped (tables, callouts, @mentions, smart dates, merged cells, column widths, colours) so agents switch to `format: "json"` (`DOCMOST_DETECT_MARKDOWN_LOSS`).
  - Busy-page protection: a full `replace` is refused when someone else saved the page within `DOCMOST_BUSY_WINDOW_MS` (default 60s, `0` disables). Append/prepend and `expected_updated_at` are unaffected.
  - `dry_run: true` on `update_page` and `edit_page` previews the change (or resulting Markdown) without writing.
- **Prompts and resources.** Six prompts (`summarize_page`, `summarize_space`, `answer_from_wiki`, `whats_new`, `draft_page`, `tidy_page`) and two resources (`docmost://guide/usage`, `docmost://guide/toolsets`). Pure text templates; clients that do not support prompts/resources simply ignore them.
- **Page tree & hygiene tools.** `get_page_tree` reads a recursive sidebar hierarchy with `max_depth`/`max_nodes` bounds. `check_space_health` flags stale, short and duplicate-titled pages using metadata only.
- **v0.98 admin tools** (new `admin` toolset): `archive_space`, `unarchive_space`, `set_space_homepage`, `get_my_profile`, `update_my_profile`, `get_my_recent_pages`. Endpoint payloads verified against a live v0.98.0 instance.
- **Streamable HTTP transport.** `DOCMOST_TRANSPORT=http` serves the same tools at `/mcp` (default `127.0.0.1:3001`); `stdio` remains the default. Stateful sessions each get an isolated Docmost client, a `mcp-session-id` header, a 30-minute idle TTL and a 50-session cap. `GET /healthz`, `DELETE /mcp`, 4 MiB body limit, optional Bearer token (`DOCMOST_HTTP_TOKEN`, constant-time comparison) and Host allowlist (`DOCMOST_HTTP_ALLOWED_HOSTS`) are included. Six new integration tests cover transport config, session lifecycle, auth, host filtering, request limits and expiry.
- Six tools for Docmost v0.98 CE: `get_backlinks_count`, `resolve_comment`, `get_workspace_info` (with `entitlements`), `list_favorites`, `add_favorite`, `remove_favorite`. Favorites are a new `DOCMOST_TOOLSETS` group; the other three extend `pages`, `comments` and `workspace`.
- `DOCMOST_TOOLSETS` now accepts `favorites`.
- `list_spaces` accepts `include_archived: true` to include archived spaces.

### Fixed
- Secret hygiene: `.env.example` no longer contains a live Bearer token; boolean env vars reject typos instead of silently disabling safety features.
- Local file safety: `upload_attachment` now requires an absolute path under the working/temp roots, rejects symlinks to elsewhere and files over 20 MiB; export filenames from HTTP headers are reduced to a bare filename.
- Streamable HTTP: session-cap check reserves a slot before the async handshake; Bearer scheme matching is case-insensitive; IPv6 Host headers parse correctly; oversized bodies close the connection; session sweep interval has a 1s floor and TTL values below 1s are rejected.
- Tool accuracy: `get_page_tree` sets `truncated` at every bound and its description no longer promises a nonexistent cursor; `check_space_health` paginates past 100 pages and reports `hasMore` from the API; comment links reject non-http(s)/mailto schemes; `set_space_homepage` checks the page belongs to the target space.
- E2E probe always closes its session and deletes its test page on failure; tool assertions check names instead of a hardcoded count.

### Changed
- **Minimum write version raised to v0.80.1** (from v0.71.0) because v0.80.1 fixed CVE-2026-48073 (REST body write could succeed without persisting). Instances older than v0.80.1 can still be read and searched but not written.
- **Body writes on locked and base pages are refused.** Docmost v0.98 adds `isLocked` and `isBase`; `edit_page` and `update_page` (with a Markdown body) now check `/pages/info` first and fail with a clear message instead of sending a write that would fail or corrupt database pages.
- Verified against Docmost **v0.98.0 CE**: all 42 original tools plus the six additions work end-to-end; `format: "json"` writes preserve the new `attrs.dir` field and all untouched block ids, and `edit_page` multi-edit batches apply in one write.

## [1.1.0] - 2026-11-21

### Added

- `edit_page`: change part of a page without rewriting the rest. It reads the page as ProseMirror JSON, applies its `edits` in order in memory and writes once, so tables, callouts, inline comments and untouched blocks come back exactly as they were. If any edit fails, nothing is written. Modes: `replace_text`, `replace_section` (keeps the heading, replaces what is under it, subsections included), `insert_in_section` (`at: "start"` or `"end"`, default: the end of the section's own body, before any subsection), `insert_after_section` (after the section and all its subsections) and `delete_section`. An optional `expected_updated_at` refuses the write if the page changed. New Markdown that cannot be represented (tables, blockquotes, callouts, images, nested or task lists, horizontal rules) is refused with an error naming the construct. Requires Docmost to accept `format: "json"` on `/api/pages/update` (verified on v0.96.0).
- `get_page` can read less: `outline` lists headings with offsets, `heading` returns one section as Markdown, and `max_chars` with `offset` page through the body.
- Size guard: `get_page` and `get_history_version` return at most 40,000 characters of text per call. When more remains the result has `truncated: true`, `total_chars` and `next_offset`; pass `next_offset` back as `offset`. `get_history_version` gains `max_chars` and `offset`. Not capped: `get_page` with `format=json`, and history content that is a JSON object.
- `DOCMOST_TOOLSETS`: optional comma list of tool groups to expose (`pages`, `spaces`, `comments`, `search`, `workspace`, `attachments`, `labels`, `members`). Unset means every tool. An unknown name stops startup with the valid names.
- `verbose: true` on the tools listed under Changed, which returns the 1.0.1 output.

### Changed

Results are smaller by default to save AI context. Anything that parses a field listed here must pass `verbose: true`.

- **All tools:** results are compact JSON, and fields whose value is `null` are omitted (absent means null).
- **`list_pages`, `list_child_pages`, `list_trash`:** items keep `id, slugId, title, icon, parentPageId, hasChildren, updatedAt`. Dropped: `spaceId, position, createdAt, creatorId, lastUpdatedById, permissions` and the per-item `space`. The shared `space` is shown once at the top of the list.
- **`search_pages`:** the per-item `spaceId` is dropped, and the per-item `space` is kept only when no `space_id` was given.
- **`create_page`, `update_page`, `restore_page`:** return `id, slugId, title, updatedAt`.
- **`duplicate_page`, `copy_page_to_space`:** return `id, slugId, title, updatedAt, parentPageId, childPageIds`.
- **`get_breadcrumbs`:** items keep `id, slugId, title, icon`. Dropped: `position, isBase, spaceId, deletedAt, hasChildren`.
- **`search_suggest`:** page suggestions drop `spaceId`.
- **`list_workspace_members`:** items keep `id, name, email, role`. Dropped: `emailVerifiedAt, avatarUrl, workspaceId, locale, timezone, settings, lastLoginAt, deactivatedAt, createdAt, updatedAt, deletedAt, hasGeneratedPassword`.
- **`list_space_members`:** items drop `avatarUrl` and `createdAt`.
- **`get_current_user`:** `user` keeps `id, name, email, role, workspaceId`; `workspace` keeps `id, name, defaultSpaceId, memberCount`. The version and read-only fields are unchanged.
- **Unchanged:** `get_page` metadata and body, `get_page_history`, `get_history_version`, `get_backlinks`, `list_page_labels`, `get_comments` and `move_page`. Their real payloads were empty or already small on the test server.
- Tool annotations now send only what differs from the MCP defaults (`readOnlyHint: true` for reads, `destructiveHint` for writes). `openWorldHint` and the redundant `readOnlyHint: false` / `destructiveHint: false` are no longer sent. Clients that follow the MCP spec's defaults see no difference.
- Tool and parameter descriptions are shorter; usage hints are kept.
- Dependencies: the lockfile now resolves `@modelcontextprotocol/sdk` 1.32.2 (was 1.30.0) and patched transitive packages (`hono`, `body-parser`, `qs`, `proxy-addr`, `fast-uri`, `ip-address`, `@hono/node-server`), clearing 8 of the 9 advisories `npm audit` reported for production dependencies. The remaining one is `zod` 3.x (memory use when validating oversized collections); the fix is the zod 4 major upgrade, which is not part of this release. `package.json` ranges are unchanged, so installs from npm already resolved current versions.

Measured with `npm run measure` on the same code paths (sizes in characters; tokens are a rough estimate of characters / 3.5):

| | 1.0.1 | 1.1.0 |
|---|---|---|
| `list_pages`, 50 items | 31,290 (about 8.9k tokens) | 7,341 (about 2.1k tokens), 76.5% smaller |
| Tool list, all tools | 24,523 (41 tools) | 24,514 (42 tools, including `edit_page`) |
| Tool list, `DOCMOST_TOOLSETS=pages` | n/a | about 12,800 (19 tools) |

The tool list is essentially unchanged in size: the MCP SDK adds about 2.1 KB of `$schema` text to every tool, which this server cannot remove. The savings are in results, and in `DOCMOST_TOOLSETS` for people who do not need every tool.

## [1.0.1] - 2026-10-09

### Fixed

- Page tools now accept a page slugId anywhere a page id is required, as the tool schemas advertise. Previously the value was passed to Docmost unchanged, and endpoints that only accept UUIDs failed with misleading errors: `list_child_pages`, `delete_page`, `restore_page` and `move_page` returned 500 Internal server error, and `export_page` returned 400 "No accessible pages to export". SlugIds are now resolved to UUIDs before the request, including for `parent_page_id` and `after_page_id`. ([#1](https://github.com/dilruwanm/docmost-community-mcp/issues/1))

## [1.0.0] - 2026-08-26

### Added

- Initial public release: MCP server for self-hosted Docmost Community Edition with page, space, comment, search, attachment, label and space-member tools.

[0.2.8]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.8
[0.2.7]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.7
[0.2.6]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.6
[0.2.5]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.5
[0.2.4]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.4
[0.2.3]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.3
[0.2.2]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.2
[0.2.1]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.1
[0.2.0]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.2.0
[0.1.2]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.1.2
[0.1.1]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.1.1
[0.1.0]: https://github.com/charlesqing/docmost-mcp-server/releases/tag/v0.1.0
[1.1.0]: https://github.com/dilruwanm/docmost-community-mcp/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/dilruwanm/docmost-community-mcp/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/dilruwanm/docmost-community-mcp/releases/tag/v1.0.0
