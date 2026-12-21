// Package core implements the Docmost API client. Port of src/client.ts
// (v0.1.2). Every call carries a deadline so a hung server cannot wedge the
// MCP session; slug resolutions and markdown-loss probes are memoized.
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
	"github.com/charlesqing/docmost-mcp-server/internal/safety"
	"github.com/charlesqing/docmost-mcp-server/internal/util"
	"github.com/charlesqing/docmost-mcp-server/internal/version"
)

// MinWriteVersion: v0.80.1 fixed CVE-2026-48073 (REST body write could
// silently succeed without persisting).
const MinWriteVersion = "0.80.1"

const (
	maxUploadBytes          = 20 * 1024 * 1024
	defaultRequestTimeoutMs = 30_000
	longRequestTimeoutMs    = 120_000
)

func userAgent() string { return "docmost-mcp-server/" + version.PackageVersion }

// APITimeoutMs reads DOCMOST_API_TIMEOUT_MS (minimum 1000ms).
func APITimeoutMs() int64 {
	raw := strings.TrimSpace(os.Getenv("DOCMOST_API_TIMEOUT_MS"))
	if raw == "" {
		return defaultRequestTimeoutMs
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 1000 {
		panic(apperrors.NewConfigError(
			"Invalid DOCMOST_API_TIMEOUT_MS: %s. Expected an integer of at least 1000", raw))
	}
	return v
}

var reUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func isUUID(v string) bool { return reUUID.MatchString(v) }

// ProbeResult mirrors the TS version probe result.
type ProbeResult struct {
	Probed  bool
	Version string
	Error   string
}

// Client talks to a self-hosted Docmost instance over its internal REST API.
type Client struct {
	config        config.Config
	token         string
	versionProbe  ProbeResult
	probeMu       sync.Mutex
	writeChecked  bool
	currentUserID string
	timeoutMs     int64
	http          *http.Client

	spaceSlugCache map[string]string
	pageSlugCache  map[string]string
	lossCache      map[string][]string
	cacheOrder     []string // FIFO keys shared by all caches, bounded at 500 each

	spaceOrder []string
	pageOrder  []string
	lossOrder  []string
}

// NewClient builds a client. Call Start on the result (kept separate for tests).
func NewClient(cfg config.Config) *Client {
	return &Client{
		config: cfg,
		token:  cfg.AuthToken,
		timeoutMs: APITimeoutMs(),
		// Node fetch (the TS implementation) ignores HTTP(S)_PROXY env vars;
		// keep the same behaviour so LAN deployments behind a machine-wide
		// proxy still connect directly.
		http:           &http.Client{Transport: &http.Transport{Proxy: nil}},
		spaceSlugCache: map[string]string{},
		pageSlugCache:  map[string]string{},
		lossCache:      map[string][]string{},
	}
}

// Safety exposes the resolved safety config.
func (c *Client) Safety() config.SafetyConfig { return c.config.Safety }

// ReadOnly reports the read-only switch.
func (c *Client) ReadOnly() bool { return c.config.ReadOnly }

// APIURL builds the absolute API URL for a path.
func (c *Client) APIURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.config.BaseURL + "/api" + path
}

func (c *Client) fetchWithTimeout(ctx context.Context, urlStr string, req *http.Request, timeoutMs int64, label string) (*http.Response, error) {
	// A per-request client timeout covers the full exchange without cancelling
	// the context, so raw responses can still be streamed by the caller.
	client := *c.http
	client.Timeout = time.Duration(timeoutMs) * time.Millisecond
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", userAgent())
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			// The caller's context expired before the per-request client
			// timeout (e.g. the 5s startup-probe budget), so quoting
			// timeoutMs here would report a deadline that never applied.
			return nil, apperrors.NewDocmostError(fmt.Sprintf(
				"Docmost API request canceled by caller context deadline (%s)", label))
		}
		return nil, err
	}
	return resp, nil
}

func (c *Client) cacheBounded(store map[string]string, order *[]string, key, value string) {
	if _, exists := store[key]; !exists {
		*order = append(*order, key)
	}
	store[key] = value
	if len(store) > 500 {
		oldest := (*order)[0]
		*order = (*order)[1:]
		delete(store, oldest)
	}
}

func (c *Client) cacheLossBounded(key string, losses []string) {
	if _, exists := c.lossCache[key]; !exists {
		c.lossOrder = append(c.lossOrder, key)
	}
	c.lossCache[key] = losses
	if len(c.lossCache) > 500 {
		oldest := c.lossOrder[0]
		c.lossOrder = c.lossOrder[1:]
		delete(c.lossCache, oldest)
	}
}

// EnsureSession loads the cached token or logs in.
func (c *Client) EnsureSession(ctx context.Context) error {
	if c.token == "" {
		c.token = util.ReadSession(c.config.SessionPath, c.config.BaseURL)
	}
	if c.token != "" {
		return nil
	}
	return c.Login(ctx)
}

// Login exchanges email/password for the authToken cookie.
func (c *Client) Login(ctx context.Context) error {
	if c.config.Email == "" || c.config.Password == "" {
		return apperrors.NewConfigError(
			"Saved session is missing or expired. Set DOCMOST_EMAIL and DOCMOST_PASSWORD, or a fresh DOCMOST_AUTH_TOKEN")
	}
	payload, _ := json.Marshal(map[string]string{"email": c.config.Email, "password": c.config.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL("/auth/login"), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.fetchWithTimeout(ctx, c.APIURL("/auth/login"), req, defaultRequestTimeoutMs, "POST /auth/login")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := parseBody(resp)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.toError("Login failed", resp.StatusCode, body)
	}
	data := util.Unwrap(body)
	if record, ok := data.(map[string]any); ok {
		if record["userHasMfa"] == true || record["requiresMfaSetup"] == true {
			return apperrors.NewConfigError(
				"This account requires MFA. This MCP server cannot complete that flow. Sign in via the Docmost UI, copy the authToken cookie, and set DOCMOST_AUTH_TOKEN")
		}
	}
	token := extractCookie(resp, "authToken")
	if token == "" {
		token = extractToken(body)
	}
	if token == "" {
		return apperrors.NewConfigError("Login succeeded but no authToken cookie was returned")
	}
	c.token = token
	return util.WriteSession(c.config.SessionPath, util.SessionFile{
		BaseURL:   c.config.BaseURL,
		Token:     token,
		ExpiresAt: util.DecodeJWTExpiry(token),
	})
}

// RequestJSON issues a POST expecting a JSON body (TS request without raw).
func (c *Client) RequestJSON(ctx context.Context, path string, body any) (any, error) {
	return c.request(ctx, path, body, false, c.timeoutMs, true)
}

// RequestRaw issues a POST and returns the raw *http.Response (TS raw: true).
// The caller must read and close the body.
func (c *Client) RequestRaw(ctx context.Context, path string, body any) (*http.Response, error) {
	v, err := c.request(ctx, path, body, true, c.timeoutMs, true)
	if err != nil {
		return nil, err
	}
	return v.(*http.Response), nil
}

func (c *Client) request(ctx context.Context, path string, body any, raw bool, timeoutMs int64, retry bool) (any, error) {
	if err := c.EnsureSession(ctx); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL(path), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", "authToken="+c.token)
	resp, err := c.fetchWithTimeout(ctx, c.APIURL(path), req, timeoutMs, "POST "+path)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == 401 && retry {
		resp.Body.Close()
		c.token = ""
		if err := c.Login(ctx); err != nil {
			return nil, err
		}
		return c.request(ctx, path, body, raw, timeoutMs, false)
	}

	if raw {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			defer resp.Body.Close()
			errorBody, perr := parseBody(resp)
			if perr != nil {
				return nil, perr
			}
			return nil, c.toError("POST "+path+" failed", resp.StatusCode, errorBody)
		}
		// Raw success: the caller owns the body and must close it.
		return resp, nil
	}

	defer resp.Body.Close()
	res, err := parseBody(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.toError("POST "+path+" failed", resp.StatusCode, res)
	}
	return util.Unwrap(res), nil
}

// Multipart uploads a file part with the long timeout window.
func (c *Client) Multipart(ctx context.Context, path string, fields map[string]string, fileName string, fileBytes []byte, contentType string) (any, error) {
	return c.multipart(ctx, path, fields, fileName, fileBytes, contentType, true)
}

func (c *Client) multipart(ctx context.Context, path string, fields map[string]string, fileName string, fileBytes []byte, contentType string, retry bool) (any, error) {
	if err := c.EnsureSession(ctx); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = writer.WriteField(k, v)
	}
	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(fileBytes); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL(path), &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", "authToken="+c.token)
	resp, err := c.fetchWithTimeout(ctx, c.APIURL(path), req, longRequestTimeoutMs, "POST "+path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 && retry {
		c.token = ""
		if err := c.Login(ctx); err != nil {
			return nil, err
		}
		return c.multipart(ctx, path, fields, fileName, fileBytes, contentType, false)
	}

	res, err := parseBody(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.toError("POST "+path+" failed", resp.StatusCode, res)
	}
	return util.Unwrap(res), nil
}

// AssertMutable refuses writes under DOCMOST_READ_ONLY.
func (c *Client) AssertMutable() error {
	if c.config.ReadOnly {
		return apperrors.NewConfigError(
			"DOCMOST_READ_ONLY is enabled. This MCP session can search and read, but cannot create, update, move, or delete wiki content.")
	}
	return nil
}

// ProbeVersion resolves the Docmost server version once per client.
// The result (including a failure) is cached; concurrent callers serialize
// on probeMu so the startup goroutine and live tool calls never race and
// never fire duplicate probes.
func (c *Client) ProbeVersion(ctx context.Context) ProbeResult {
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	return c.probeLocked(ctx)
}

// probeLocked carries the actual probe work and must be called with
// probeMu held. The network round trip therefore also holds the lock —
// worst case one API call (or the 5s startup budget) before other
// probe waiters proceed. Nothing on this call path re-enters probeMu.
func (c *Client) probeLocked(ctx context.Context) ProbeResult {
	if c.versionProbe.Probed {
		return c.versionProbe
	}
	resp, err := c.RequestRaw(ctx, "/version", map[string]any{})
	if err == nil {
		defer resp.Body.Close()
		payload, perr := parseBody(resp)
		if perr == nil {
			v := util.ParseVersion(util.Unwrap(payload))
			if v == "" {
				v = util.ParseVersion(payload)
			}
			if v == "" {
				v = parseVersionFromHeaders(resp.Header)
			}
			if v != "" {
				c.versionProbe = ProbeResult{Probed: true, Version: v}
				return c.versionProbe
			}
			preview := ""
			if s, ok := payload.(string); ok {
				preview = s
			} else if payload != nil {
				b, _ := json.Marshal(payload)
				preview = string(b)
			}
			if len(preview) > 180 {
				preview = preview[:180]
			}
			if preview == "" {
				preview = "empty body"
			}
			c.versionProbe = ProbeResult{Probed: true,
				Error: "POST /api/version returned no currentVersion (" + preview + ")"}
			return c.versionProbe
		}
		err = perr
	}
	c.versionProbe = ProbeResult{Probed: true, Error: err.Error()}
	return c.versionProbe
}

// SessionInfo summarises write support for tool output.
func (c *Client) SessionInfo(ctx context.Context) map[string]any {
	probe := c.ProbeVersion(ctx)
	var mdWrites any
	if probe.Version != "" {
		mdWrites = util.CompareSemver(probe.Version, MinWriteVersion) >= 0
	}
	return map[string]any{
		"docmostVersion":          nilIfEmpty(probe.Version),
		"versionProbeError":       nilIfEmpty(probe.Error),
		"readOnly":                c.config.ReadOnly,
		"markdownWritesSupported": mdWrites,
	}
}

// AssertWritable checks the read-only switch and the minimum write version.
// The fast path and writeChecked are guarded by the same probeMu as the
// version cache — the background startup goroutine writes it concurrently.
func (c *Client) AssertWritable(ctx context.Context) (string, error) {
	if err := c.AssertMutable(); err != nil {
		return "", err
	}
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	if c.writeChecked {
		if c.versionProbe.Probed {
			return c.versionProbe.Version, nil
		}
		return "", nil
	}
	probe := c.probeLocked(ctx)
	c.writeChecked = true
	if probe.Version != "" && util.CompareSemver(probe.Version, MinWriteVersion) < 0 {
		return "", apperrors.NewVersionError(
			"Docmost %s cannot persist page bodies over REST. Upgrade to v%s or later. Title-only updates still work.",
			probe.Version, MinWriteVersion)
	}
	return probe.Version, nil
}

// ConfirmMarkdownWrite validates that a markdown write actually took.
func (c *Client) ConfirmMarkdownWrite(page any, sentMarkdown string) error {
	record, ok := page.(map[string]any)
	if !ok || page == nil {
		return nil
	}
	if content, ok := record["content"].(map[string]any); ok && content != nil {
		return apperrors.NewVersionError(
			"The server ignored format=markdown and returned ProseMirror JSON. This Docmost build is too old for in-place Markdown writes. Upgrade to v%s+", MinWriteVersion)
	}
	if content, ok := record["content"].(string); ok {
		if strings.TrimSpace(sentMarkdown) != "" && strings.TrimSpace(content) == "" {
			return apperrors.NewDocmostError("Page update returned empty Markdown content")
		}
	}
	return nil
}

// AssertPageEditable refuses locked pages and base (database) pages.
func (c *Client) AssertPageEditable(page util.Json, pageID string) error {
	if page["isLocked"] == true {
		return apperrors.NewDocmostError(
			"Page " + pageID + " is locked in Docmost. Unlock it in the UI before editing its body.")
	}
	if page["isBase"] == true {
		return apperrors.NewDocmostError(
			"Page " + pageID + " is a Docmost base (database). Body edits are not supported; use the Docmost UI for base rows.")
	}
	return nil
}

// GetCurrentUserID caches the authenticated user id (busy-page ownership).
func (c *Client) GetCurrentUserID(ctx context.Context) string {
	if c.currentUserID != "" {
		return c.currentUserID
	}
	me, err := c.RequestJSON(ctx, "/users/me", map[string]any{})
	if err != nil {
		return ""
	}
	record, ok := me.(map[string]any)
	if !ok {
		return ""
	}
	if user, ok := record["user"].(map[string]any); ok {
		if id, ok := user["id"].(string); ok {
			c.currentUserID = id
			return id
		}
	}
	if id, ok := record["id"].(string); ok {
		c.currentUserID = id
	}
	return c.currentUserID
}

// VerifyBodyWrite re-reads a page after a body write and fails when the new
// content is missing (COLLAB_DISABLE_REDIS builds can 200 without persisting).
func (c *Client) VerifyBodyWrite(ctx context.Context, pageID, operation, expectedMarkdown string) error {
	if !c.config.Safety.VerifyWrites || strings.TrimSpace(expectedMarkdown) == "" {
		return nil
	}
	probe, err := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": pageID, "format": "markdown"})
	if err != nil {
		return err
	}
	actual := ""
	if record, ok := probe.(map[string]any); ok {
		actual, _ = record["content"].(string)
	}
	expected := strings.TrimSpace(expectedMarkdown)
	ok := false
	trimmed := strings.TrimSpace(actual)
	if operation == "replace" {
		ok = trimmed == expected
	} else {
		ok = strings.Contains(actual, expected)
	}
	if !ok {
		return apperrors.NewDocmostError(fmt.Sprintf(
			"Write to page %s returned success but the content did not persist as expected (operation=%s, expected %d chars, got %d chars). The server may have COLLAB_DISABLE_REDIS enabled. Nothing is corrupted, but treat this write as failed. Set DOCMOST_VERIFY_WRITES=0 to disable this check.",
			pageID, operation, len([]rune(expected)), len([]rune(trimmed))))
	}
	return nil
}

// EditPage reads the page as PM JSON, applies the edits in memory, writes once.
func (c *Client) EditPage(ctx context.Context, pageIDOrSlug string, edits []util.PageEdit, expectedUpdatedAt string) (util.Json, error) {
	if _, err := c.AssertWritable(ctx); err != nil {
		return nil, err
	}
	page, err := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": pageIDOrSlug, "format": "json"})
	if err != nil {
		return nil, err
	}
	record, ok := page.(map[string]any)
	if !ok {
		return nil, apperrors.NewDocmostError("Page not found or has no readable body: " + pageIDOrSlug)
	}
	if err := c.AssertPageEditable(record, pageIDOrSlug); err != nil {
		return nil, err
	}
	doc := pmContent(record)
	if doc == nil {
		return nil, apperrors.NewDocmostError("Page not found or has no readable body: " + pageIDOrSlug)
	}
	pageID, _ := record["id"].(string)
	if pageID == "" {
		return nil, apperrors.NewDocmostError("Page not found or has no readable body: " + pageIDOrSlug)
	}
	if expectedUpdatedAt != "" {
		got, _ := record["updatedAt"].(string)
		a := parseTimeToMillis(expectedUpdatedAt)
		b := parseTimeToMillis(got)
		if a != b {
			return nil, apperrors.NewDocmostError(fmt.Sprintf(
				"Page changed since %s (now %s). Nothing was written; read the page again and retry.",
				expectedUpdatedAt, got))
		}
	}
	edited, applied, err := util.ApplyEdits(doc, edits)
	if err != nil {
		return nil, err
	}
	return c.commitEdit(ctx, pageID, record["slugId"], record["title"], edited, applied)
}

// DryRunEdit applies edits in memory and returns the resulting Markdown.
func (c *Client) DryRunEdit(ctx context.Context, pageIDOrSlug string, edits []util.PageEdit) (util.Json, error) {
	page, err := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": pageIDOrSlug, "format": "json"})
	if err != nil {
		return nil, err
	}
	record, ok := page.(map[string]any)
	if !ok {
		return nil, apperrors.NewDocmostError("Page not found or has no readable body: " + pageIDOrSlug)
	}
	if err := c.AssertPageEditable(record, pageIDOrSlug); err != nil {
		return nil, err
	}
	doc := pmContent(record)
	if doc == nil {
		return nil, apperrors.NewDocmostError("Page not found or has no readable body: " + pageIDOrSlug)
	}
	edited, applied, err := util.ApplyEdits(doc, edits)
	if err != nil {
		return nil, err
	}
	return util.Json{
		"id":         record["id"],
		"slugId":     record["slugId"],
		"title":      record["title"],
		"updatedAt":  record["updatedAt"],
		"dry_run":    true,
		"edits":      applied,
		"markdown":   util.ProseMirrorToMarkdown(edited),
		"note":       "Preview only. Nothing was written; drop dry_run to apply.",
	}, nil
}

func pmContent(record util.Json) util.Json {
	raw, ok := record["content"]
	if !ok {
		return nil
	}
	switch v := raw.(type) {
	case string:
		var doc util.Json
		if err := json.Unmarshal([]byte(v), &doc); err != nil || doc == nil {
			return nil
		}
		return doc
	case map[string]any:
		return v
	}
	return nil
}

func (c *Client) commitEdit(ctx context.Context, pageID string, slugID, title any, edited util.Json, applied []any) (util.Json, error) {
	updated, err := c.RequestJSON(ctx, "/pages/update", map[string]any{
		"pageId":    pageID,
		"content":   edited,
		"format":    "json",
		"operation": "replace",
	})
	if err != nil {
		return nil, err
	}
	if c.config.Safety.VerifyWrites {
		probe, err := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": pageID, "format": "json"})
		if err != nil {
			return nil, err
		}
		probeRecord, _ := probe.(map[string]any)
		readback := pmContent(probeRecord)
		if readback != nil && util.ProseMirrorToMarkdown(readback) != util.ProseMirrorToMarkdown(edited) {
			return nil, apperrors.NewDocmostError(
				"Edit to page " + pageID + " returned success but the content did not persist as expected. " +
					"The server may have COLLAB_DISABLE_REDIS enabled. Nothing is corrupted, but treat this edit as failed. " +
					"Set DOCMOST_VERIFY_WRITES=0 to disable this check.")
		}
	}
	record, _ := updated.(map[string]any)
	out := util.Json{"edits": applied}
	if record != nil {
		if v, ok := record["id"]; ok && v != nil {
			out["id"] = v
		} else {
			out["id"] = pageID
		}
		if v, ok := record["slugId"]; ok && v != nil {
			out["slugId"] = v
		} else {
			out["slugId"] = slugID
		}
		if v, ok := record["title"]; ok && v != nil {
			out["title"] = v
		} else {
			out["title"] = title
		}
		out["updatedAt"] = record["updatedAt"]
	} else {
		out["id"] = pageID
		out["slugId"] = slugID
		out["title"] = title
	}
	return out, nil
}

// ResolveSpaceId maps a UUID or slug to the space UUID, paging through every
// space so slugs beyond the first 100 still resolve.
func (c *Client) ResolveSpaceId(ctx context.Context, spaceIDOrSlug string) (string, error) {
	if isUUID(spaceIDOrSlug) {
		return spaceIDOrSlug, nil
	}
	if cached, ok := c.spaceSlugCache[spaceIDOrSlug]; ok {
		return cached, nil
	}
	var listed []util.Json
	cursor := ""
	for {
		body := map[string]any{"limit": 100}
		if cursor != "" {
			body["cursor"] = cursor
		}
		result, err := c.RequestJSON(ctx, "/spaces", body)
		if err != nil {
			return "", err
		}
		items := util.AsItems(result)
		for _, item := range items.Items {
			if m, ok := item.(map[string]any); ok {
				listed = append(listed, m)
			}
		}
		meta := items.Meta
		next := ""
		if meta != nil {
			if s, ok := meta["nextCursor"].(string); ok {
				next = s
			} else if s, ok := meta["cursor"].(string); ok {
				next = s
			}
		}
		if len(items.Items) == 0 {
			break
		}
		if next == "" {
			break
		}
		cursor = next
	}
	var match util.Json
	for _, space := range listed {
		if slug, _ := space["slug"].(string); slug == spaceIDOrSlug {
			match = space
			break
		}
		if id, _ := space["id"].(string); id == spaceIDOrSlug {
			match = space
			break
		}
	}
	if match == nil {
		return "", apperrors.NewDocmostError("Space not found: " + spaceIDOrSlug)
	}
	id, _ := match["id"].(string)
	c.cacheBounded(c.spaceSlugCache, &c.spaceOrder, spaceIDOrSlug, id)
	if slug, ok := match["slug"].(string); ok {
		c.cacheBounded(c.spaceSlugCache, &c.spaceOrder, slug, id)
	}
	return id, nil
}

// ResolvePageID maps a UUID or slugId to the page UUID.
func (c *Client) ResolvePageID(ctx context.Context, pageIDOrSlug string) (string, error) {
	if isUUID(pageIDOrSlug) {
		return pageIDOrSlug, nil
	}
	if cached, ok := c.pageSlugCache[pageIDOrSlug]; ok {
		return cached, nil
	}
	page, err := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": pageIDOrSlug})
	if err != nil {
		return "", err
	}
	record, ok := page.(map[string]any)
	if !ok {
		return "", apperrors.NewDocmostError("Page not found: " + pageIDOrSlug)
	}
	id, ok := record["id"].(string)
	if !ok || id == "" {
		return "", apperrors.NewDocmostError("Page not found: " + pageIDOrSlug)
	}
	c.cacheBounded(c.pageSlugCache, &c.pageOrder, pageIDOrSlug, id)
	if slug, ok := record["slugId"].(string); ok {
		c.cacheBounded(c.pageSlugCache, &c.pageOrder, slug, id)
	}
	return id, nil
}

// MovePositionInput mirrors TS ComputeMovePosition input.
type MovePositionInput struct {
	PageID      string
	ParentPageID string
	Position    string // "first" | "last" | explicit key
	AfterPageID string
}

// ComputeMovePosition derives a fractional position key for move operations.
func (c *Client) ComputeMovePosition(ctx context.Context, in MovePositionInput) (string, error) {
	if in.Position != "" && in.Position != "first" && in.Position != "last" {
		if len(in.Position) < 5 || len(in.Position) > 12 {
			return "", apperrors.NewDocmostError("position must be 5-12 characters, or first/last")
		}
		return in.Position, nil
	}

	var siblingsPayload any
	var err error
	if in.ParentPageID != "" {
		siblingsPayload, err = c.RequestJSON(ctx, "/pages/sidebar-pages", map[string]any{
			"pageId": in.ParentPageID, "limit": 100,
		})
	} else {
		info, ierr := c.RequestJSON(ctx, "/pages/info", map[string]any{"pageId": in.PageID})
		if ierr != nil {
			return "", ierr
		}
		spaceID, _ := info.(map[string]any)["spaceId"].(string)
		siblingsPayload, err = c.RequestJSON(ctx, "/pages/sidebar-pages", map[string]any{
			"spaceId": spaceID, "limit": 100,
		})
	}
	if err != nil {
		return "", err
	}
	items := util.AsItems(siblingsPayload).Items
	type sib struct {
		id       string
		position string
	}
	var others []sib
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		if id == in.PageID {
			continue
		}
		pos, _ := m["position"].(string)
		others = append(others, sib{id: id, position: pos})
	}

	if in.AfterPageID != "" {
		index := -1
		for i, s := range others {
			if s.id == in.AfterPageID {
				index = i
				break
			}
		}
		var before, after string
		if index >= 0 {
			before = others[index].position
			if index+1 < len(others) {
				after = others[index+1].position
			}
		}
		return util.GeneratePosition(before, after), nil
	}
	if in.Position == "first" {
		var first string
		if len(others) > 0 {
			first = others[0].position
		}
		return util.GeneratePosition("", first), nil
	}
	var last string
	if len(others) > 0 {
		last = others[len(others)-1].position
	}
	return util.GeneratePosition(last, ""), nil
}

// CommentContent serialises Markdown into the JSON string Docmost expects.
func (c *Client) CommentContent(markdown string) string {
	b, _ := json.Marshal(util.MarkdownToProseMirror(markdown))
	return string(b)
}

// UploadFile posts a page attachment from an absolute path under safe roots.
func (c *Client) UploadFile(ctx context.Context, pageID, filePath string) (any, error) {
	if !filepath.IsAbs(filePath) {
		return nil, apperrors.NewDocmostError("file_path must be an absolute path")
	}
	real, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return nil, apperrors.NewDocmostError("File not found: " + filePath)
	}
	cwd, _ := os.Getwd()
	tmp := os.TempDir()
	roots := []string{absPath(cwd), absPath(tmp)}
	inside := false
	for _, root := range roots {
		if real == root || strings.HasPrefix(real, root+string(filepath.Separator)) {
			inside = true
			break
		}
	}
	if !inside {
		return nil, apperrors.NewDocmostError(
			"Refusing to upload files outside the server working directory or OS temp directory")
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, apperrors.NewDocmostError("file_path must point to a regular file")
	}
	if info.Size() > maxUploadBytes {
		return nil, apperrors.NewDocmostError("File exceeds the 20 MiB upload limit")
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return nil, err
	}
	return c.Multipart(ctx, "/files/upload", map[string]string{"pageId": pageID}, filepath.Base(real), data, "")
}

// ImportPage uploads a Markdown file to create a page.
func (c *Client) ImportPage(ctx context.Context, spaceID, title, markdown, parentPageID string) (any, error) {
	fields := map[string]string{"spaceId": spaceID}
	if parentPageID != "" {
		fields["parentPageId"] = parentPageID
	}
	body := markdown
	if !strings.HasPrefix(markdown, "#") {
		body = "# " + title + "\n\n" + markdown
	}
	return c.Multipart(ctx, "/pages/import", fields, "import.md", []byte(body), "text/markdown")
}

// MarkdownLosses memoizes loss probes per page revision.
func (c *Client) MarkdownLosses(ctx context.Context, pageID string, updatedAt any, probe func() (util.Json, error)) ([]string, error) {
	key := pageID + "|" + fmt.Sprintf("%v", updatedAt)
	if cached, ok := c.lossCache[key]; ok {
		return cached, nil
	}
	asJSON, err := probe()
	if err != nil {
		return nil, err
	}
	var doc any
	switch v := asJSON["content"].(type) {
	case string:
		if err := json.Unmarshal([]byte(v), &doc); err != nil {
			return nil, err
		}
	default:
		doc = v
	}
	losses := safety.DetectMarkdownLosses(doc)
	c.cacheLossBounded(key, losses)
	return losses, nil
}

func extractCookie(resp *http.Response, name string) string {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name && cookie.Value != "" {
			return cookie.Value
		}
	}
	// Fallback: scan raw Set-Cookie headers (Go normalises cookie names).
	for _, header := range resp.Header.Values("Set-Cookie") {
		re := regexp.MustCompile(regexp.QuoteMeta(name) + `=([^;]+)`)
		if m := re.FindStringSubmatch(header); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

func extractToken(body any) string {
	data := util.Unwrap(body)
	record, ok := data.(map[string]any)
	if !ok {
		return ""
	}
	if t, ok := record["authToken"].(string); ok {
		return t
	}
	if t, ok := record["token"].(string); ok {
		return t
	}
	return ""
}

// maxResponseBytes caps JSON/API response bodies so a misbehaving or
// compromised Docmost backend cannot OOM the process with one huge reply.
const maxResponseBytes = 32 << 20 // 32 MiB

func parseBody(resp *http.Response) (any, error) {
	if resp.ContentLength > maxResponseBytes {
		return nil, fmt.Errorf("response body of %d bytes exceeds the %d MiB cap", resp.ContentLength, maxResponseBytes>>20)
	}
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(text) > maxResponseBytes {
		return nil, fmt.Errorf("response body exceeds the %d MiB cap", maxResponseBytes>>20)
	}
	s := string(text)
	if s == "" {
		return nil, nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return s, nil
	}
	return parsed, nil
}

func (c *Client) toError(prefix string, status int, body any) *apperrors.DocmostError {
	data := util.Unwrap(body)
	message := ""
	if record, ok := data.(map[string]any); ok {
		if m, ok := record["message"].(string); ok {
			message = m
		}
	} else if s, ok := data.(string); ok {
		message = s
	} else if data != nil {
		b, _ := json.Marshal(data)
		message = string(b)
	}
	if message == "" && data == nil {
		message = ""
	}
	text := fmt.Sprintf("%s (%d)", prefix, status)
	if message != "" {
		text += ": " + message
	}
	return &apperrors.DocmostError{Message: text, Status: status, Body: body}
}

func parseVersionFromHeaders(headers http.Header) string {
	for _, name := range []string{"X-Docmost-Version", "X-App-Version"} {
		v := strings.TrimSpace(headers.Get(name))
		if v != "" {
			if parsed := util.ParseVersion(v); parsed != "" {
				return parsed
			}
		}
	}
	return ""
}

func parseTimeToMillis(s string) int64 {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}
