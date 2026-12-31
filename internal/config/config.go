// Package config loads and validates the environment configuration.
// Port of src/config.ts (v0.1.2).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	apperrors "github.com/charlesqing/docmost-mcp-server/internal/errors"
)

// ToolsetNames lists valid DOCMOST_TOOLSETS entries; unknown names fail fast.
var ToolsetNames = []string{
	"pages", "spaces", "comments", "search", "workspace",
	"attachments", "labels", "members", "favorites", "admin",
}

// TransportName selects the MCP transport.
type TransportName string

const (
	TransportStdio TransportName = "stdio"
	TransportHTTP  TransportName = "http"
)

// HTTPConfig groups the Streamable HTTP transport settings.
type HTTPConfig struct {
	Host         string
	Port         int
	Path         string
	Token        string
	AllowedHosts []string
	JSONResponse bool
	MaxSessions  int
	SessionTTLms int64
	MetricsOff   bool
}

// DefaultHTTPConfig mirrors DEFAULT_HTTP_CONFIG in config.ts.
var DefaultHTTPConfig = HTTPConfig{
	Host:         "127.0.0.1",
	Port:         3001,
	Path:         "/mcp",
	JSONResponse: false,
	MaxSessions:  50,
	SessionTTLms: 30 * 60 * 1000,
}

// SafetyConfig holds the opt-out safety switches.
type SafetyConfig struct {
	UntrustedWrap      bool
	VerifyWrites       bool
	DetectMarkdownLoss bool
	BusyWindowMs       int64
}

// DefaultSafetyConfig mirrors DEFAULT_SAFETY_CONFIG: everything on, 60s busy window.
var DefaultSafetyConfig = SafetyConfig{
	UntrustedWrap:      true,
	VerifyWrites:       true,
	DetectMarkdownLoss: true,
	BusyWindowMs:       60_000,
}

// Account is one extra Docmost identity exposed through its own gateway
// Bearer token (DOCMOST_ACCOUNTS, HTTP transport only). Requests carrying
// this token act as this account; the page creator/actor is Docmost's own
// authenticated user for those credentials.
type Account struct {
	Name        string
	Token       string // gateway Bearer token presented by the MCP client
	Email       string
	Password    string
	AuthToken   string
	SessionPath string
}

// Config is the fully resolved runtime configuration.
type Config struct {
	BaseURL     string
	Email       string
	Password    string
	AuthToken   string
	SessionPath string
	ReadOnly    bool
	ProbesOff   bool // DOCMOST_PROBE_OFF=true skips the background startup probe
	Toolsets    []string // empty = every tool
	Accounts    []Account // HTTP only: extra token→account mappings
	Transport   TransportName
	HTTP        HTTPConfig
	Safety      SafetyConfig
}

func required(name string) string {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		panic(apperrors.NewConfigError("Missing required environment variable %s", name))
	}
	return v
}

func optional(name string) string {
	return strings.TrimSpace(os.Getenv(name))
}

var trueFlags = map[string]bool{"1": true, "true": true, "yes": true, "on": true}
var falseFlags = map[string]bool{"0": true, "false": true, "no": true, "off": true}

func parseFlag(name, value string, fallback *bool) bool {
	raw := strings.ToLower(strings.TrimSpace(value))
	if raw == "" {
		if fallback != nil {
			return *fallback
		}
		panic(apperrors.NewConfigError("Missing boolean environment variable %s", name))
	}
	if trueFlags[raw] {
		return true
	}
	if falseFlags[raw] {
		return false
	}
	panic(apperrors.NewConfigError("Invalid %s: %s. Expected 1/0, true/false, yes/no or on/off", name, value))
}

func boolEnv(name string, fallback bool) bool {
	return parseFlag(name, os.Getenv(name), &fallback)
}

// toolsets returns nil when unset, meaning every tool is served.
func toolsets() []string {
	raw := optional("DOCMOST_TOOLSETS")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var names []string
	for _, p := range parts {
		n := strings.ToLower(strings.TrimSpace(p))
		if n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	valid := map[string]bool{}
	for _, t := range ToolsetNames {
		valid[t] = true
	}
	var unknown []string
	for _, n := range names {
		if !valid[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		panic(apperrors.NewConfigError(
			"Unknown DOCMOST_TOOLSETS: %s. Valid names: %s",
			strings.Join(unknown, ", "), strings.Join(ToolsetNames, ", ")))
	}
	return names
}

func transport() TransportName {
	v := strings.ToLower(optional("DOCMOST_TRANSPORT"))
	if v == "" {
		v = "stdio"
	}
	switch v {
	case "stdio":
		return TransportStdio
	case "http", "streamable-http", "streamable_http":
		return TransportHTTP
	}
	panic(apperrors.NewConfigError("Unknown DOCMOST_TRANSPORT: %s. Valid values: stdio, http", v))
}

func httpPort() int {
	raw := optional("DOCMOST_HTTP_PORT")
	if raw == "" {
		return DefaultHTTPConfig.Port
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		panic(apperrors.NewConfigError(
			"Invalid DOCMOST_HTTP_PORT: %s. Expected an integer between 1 and 65535", raw))
	}
	return port
}

func httpMaxSessions() int {
	raw := optional("DOCMOST_HTTP_MAX_SESSIONS")
	if raw == "" {
		return DefaultHTTPConfig.MaxSessions
	}
	max, err := strconv.Atoi(raw)
	if err != nil || max < 1 {
		panic(apperrors.NewConfigError(
			"Invalid DOCMOST_HTTP_MAX_SESSIONS: %s. Expected a positive integer", raw))
	}
	return max
}

func httpSessionTTLms() int64 {
	raw := optional("DOCMOST_HTTP_SESSION_TTL_MS")
	if raw == "" {
		return DefaultHTTPConfig.SessionTTLms
	}
	ttl, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ttl < 0 {
		panic(apperrors.NewConfigError(
			"Invalid DOCMOST_HTTP_SESSION_TTL_MS: %s. Expected a non-negative integer", raw))
	}
	if ttl > 0 && ttl < 1000 {
		panic(apperrors.NewConfigError(
			"Invalid DOCMOST_HTTP_SESSION_TTL_MS: %s. Minimum is 1000ms", raw))
	}
	return ttl
}

func httpPath() string {
	p := optional("DOCMOST_HTTP_PATH")
	if p == "" {
		p = DefaultHTTPConfig.Path
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func safetyConfig() SafetyConfig {
	busyRaw := optional("DOCMOST_BUSY_WINDOW_MS")
	var busyWindow int64 = DefaultSafetyConfig.BusyWindowMs
	if busyRaw != "" {
		v, err := strconv.ParseInt(busyRaw, 10, 64)
		if err != nil || v < 0 {
			panic(apperrors.NewConfigError(
				"Invalid DOCMOST_BUSY_WINDOW_MS: %s. Expected a non-negative integer", busyRaw))
		}
		busyWindow = v
	}
	return SafetyConfig{
		UntrustedWrap:      boolEnv("DOCMOST_UNTRUSTED_WRAP", DefaultSafetyConfig.UntrustedWrap),
		VerifyWrites:       boolEnv("DOCMOST_VERIFY_WRITES", DefaultSafetyConfig.VerifyWrites),
		DetectMarkdownLoss: boolEnv("DOCMOST_DETECT_MARKDOWN_LOSS", DefaultSafetyConfig.DetectMarkdownLoss),
		BusyWindowMs:       busyWindow,
	}
}

func httpConfig() HTTPConfig {
	var allowedHosts []string
	for _, h := range strings.Split(optional("DOCMOST_HTTP_ALLOWED_HOSTS"), ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			allowedHosts = append(allowedHosts, h)
		}
	}
	return HTTPConfig{
		Host:         orDefault(optional("DOCMOST_HTTP_HOST"), DefaultHTTPConfig.Host),
		Port:         httpPort(),
		Path:         httpPath(),
		Token:        optional("DOCMOST_HTTP_TOKEN"),
		AllowedHosts: allowedHosts,
		JSONResponse: parseFlag("DOCMOST_HTTP_JSON_RESPONSE", os.Getenv("DOCMOST_HTTP_JSON_RESPONSE"), boolPtr(false)),
		MaxSessions:  httpMaxSessions(),
		SessionTTLms: httpSessionTTLms(),
		MetricsOff:   parseFlag("DOCMOST_HTTP_METRICS_OFF", os.Getenv("DOCMOST_HTTP_METRICS_OFF"), boolPtr(false)),
	}
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func boolPtr(b bool) *bool { return &b }

// accounts parses DOCMOST_ACCOUNTS: a JSON array of extra identities, each
// with its own gateway Bearer token and Docmost credentials. Keys are
// lower-case; "auth_token"/"authToken" and "session_path"/"sessionPath" are
// both accepted.
//
//	[{"name":"alice","token":"gw-alice","email":"a@x.com","password":"..."},
//	 {"name":"bob","token":"gw-bob","auth_token":"<docmost JWT>"}]
func accounts() []Account {
	raw := optional("DOCMOST_ACCOUNTS")
	if raw == "" {
		return nil
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		panic(apperrors.NewConfigError("Invalid DOCMOST_ACCOUNTS JSON: %v", err))
	}
	if len(entries) == 0 {
		panic(apperrors.NewConfigError("DOCMOST_ACCOUNTS must be a non-empty JSON array"))
	}
	pick := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	seenToken := map[string]bool{}
	seenName := map[string]bool{}
	out := make([]Account, 0, len(entries))
	for i, m := range entries {
		acc := Account{
			Name:        pick(m, "name"),
			Token:       pick(m, "token"),
			Email:       pick(m, "email"),
			Password:    pick(m, "password"),
			AuthToken:   pick(m, "auth_token", "authToken"),
			SessionPath: pick(m, "session_path", "sessionPath"),
		}
		if acc.Token == "" {
			panic(apperrors.NewConfigError("DOCMOST_ACCOUNTS[%d]: missing \"token\"", i))
		}
		if acc.AuthToken == "" && (acc.Email == "" || acc.Password == "") {
			panic(apperrors.NewConfigError(
				"DOCMOST_ACCOUNTS[%d] (%s): set email+password or auth_token", i, acc.Token))
		}
		if acc.Name == "" {
			acc.Name = fmt.Sprintf("account%d", i+1)
		}
		// Names land in log lines and session file names (session-<name>.json):
		// anything that breaks a file path would silently corrupt the session
		// cache location. Non-ASCII (e.g. Chinese remarks) is fine and expected.
		if strings.ContainsAny(acc.Name, `/\`) || acc.Name == "." || acc.Name == ".." ||
			strings.ContainsFunc(acc.Name, unicode.IsControl) {
			panic(apperrors.NewConfigError(
				"DOCMOST_ACCOUNTS[%d]: invalid name %q (must not contain path separators, dot-only segments or control characters)", i, acc.Name))
		}
		if seenToken[acc.Token] {
			panic(apperrors.NewConfigError("DOCMOST_ACCOUNTS[%d]: duplicate token", i))
		}
		if seenName[acc.Name] {
			panic(apperrors.NewConfigError("DOCMOST_ACCOUNTS[%d]: duplicate name %q", i, acc.Name))
		}
		seenToken[acc.Token] = true
		seenName[acc.Name] = true
		out = append(out, acc)
	}
	return out
}

// Load resolves the environment into a Config. It panics with *ConfigError on
// invalid input; main recovers and prints the message (matching the TS main().
// catch behaviour).
func Load() Config {
	rawURL := strings.TrimRight(required("DOCMOST_URL"), "/")
	baseURL := strings.TrimSuffix(rawURL, "/api")
	email := optional("DOCMOST_EMAIL")
	password := optional("DOCMOST_PASSWORD")
	authToken := optional("DOCMOST_AUTH_TOKEN")
	mode := transport()

	if authToken == "" && (email == "" || password == "") {
		panic(apperrors.NewConfigError(
			"Set DOCMOST_EMAIL and DOCMOST_PASSWORD, or DOCMOST_AUTH_TOKEN"))
	}

	sessionPath := optional("DOCMOST_SESSION_PATH")
	if sessionPath == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			sessionPath = filepath.Join(home, ".docmost-mcp-server", "session.json")
		} else {
			sessionPath = "session.json"
		}
	}

	cfg := Config{
		BaseURL:     baseURL,
		Email:       email,
		Password:    password,
		AuthToken:   authToken,
		SessionPath: sessionPath,
		ReadOnly:    parseFlag("DOCMOST_READ_ONLY", os.Getenv("DOCMOST_READ_ONLY"), boolPtr(false)),
		ProbesOff:   parseFlag("DOCMOST_PROBE_OFF", os.Getenv("DOCMOST_PROBE_OFF"), boolPtr(false)),
		Toolsets:    toolsets(),
		Transport:   mode,
		Safety:      safetyConfig(),
	}
	if mode == TransportHTTP {
		cfg.HTTP = httpConfig()
	} else {
		cfg.HTTP = DefaultHTTPConfig
	}
	// Extra identities are an HTTP-gateway feature: selection happens by the
	// gateway Bearer token on each request, which stdio cannot express.
	if raw := optional("DOCMOST_ACCOUNTS"); raw != "" {
		if mode != TransportHTTP {
			panic(apperrors.NewConfigError(
				"DOCMOST_ACCOUNTS requires DOCMOST_TRANSPORT=http"))
		}
		if cfg.HTTP.Token == "" {
			panic(apperrors.NewConfigError(
				"DOCMOST_ACCOUNTS requires DOCMOST_HTTP_TOKEN: without a default token there is no per-request account selection"))
		}
		accs := accounts()
		for _, acc := range accs {
			if acc.Token == cfg.HTTP.Token {
				panic(apperrors.NewConfigError(
					"DOCMOST_ACCOUNTS token collides with DOCMOST_HTTP_TOKEN"))
			}
		}
		cfg.Accounts = accs
	}
	return cfg
}
