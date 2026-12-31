package core

import (
	"context"
	"crypto/subtle"
	"fmt"
	"path/filepath"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
)

// Pool multiplexes Docmost identities behind one MCP endpoint. The default
// client serves the primary DOCMOST_EMAIL/PASSWORD / DOCMOST_AUTH_TOKEN
// credentials; every extra config.Account gets its own Client — isolated
// login session, version-probe cache, busy-window and write-verification
// state — selected per HTTP request by its gateway Bearer token.
type Pool struct {
	defaultClient *Client
	extras        []accountEntry
}

type accountEntry struct {
	token  string // gateway Bearer token presented by the MCP client
	name   string // display name for logs
	client *Client
}

// NamedClient pairs a client with the account name used in logs and probes.
type NamedClient struct {
	Name   string
	Client *Client
}

// NewPool builds the default client plus one client per configured account.
// Session files never collide: each account without an explicit
// session_path derives "session-<name>.json" next to the default path.
func NewPool(cfg config.Config) *Pool {
	p := &Pool{defaultClient: NewClient(cfg)}
	for i, acc := range cfg.Accounts {
		acfg := cfg
		acfg.Email = acc.Email
		acfg.Password = acc.Password
		acfg.AuthToken = acc.AuthToken
		name := acc.Name
		if name == "" {
			name = fmt.Sprintf("account%d", i+1)
		}
		if acc.SessionPath != "" {
			acfg.SessionPath = acc.SessionPath
		} else {
			acfg.SessionPath = deriveSessionPath(cfg.SessionPath, name)
		}
		p.extras = append(p.extras, accountEntry{
			token:  acc.Token,
			name:   name,
			client: NewClient(acfg),
		})
	}
	return p
}

// deriveSessionPath swaps the default session file's base name for a
// per-account one: ~/.docmost-mcp-server/session.json +
// "alice" → ~/.docmost-mcp-server/session-alice.json.
func deriveSessionPath(defaultPath, name string) string {
	dir := filepath.Dir(defaultPath)
	return filepath.Join(dir, "session-"+name+".json")
}

// Default returns the primary-account client (main token / loopback no-auth).
func (p *Pool) Default() *Client { return p.defaultClient }

// Count returns the number of extra accounts.
func (p *Pool) Count() int { return len(p.extras) }

// ByToken resolves an extra account by its gateway Bearer token using a
// constant-time comparison per entry. Returns false when no extra account
// matches; callers must fall back to the default client.
func (p *Pool) ByToken(provided string) (*Client, bool) {
	for _, e := range p.extras {
		if subtle.ConstantTimeCompare([]byte(provided), []byte(e.token)) == 1 {
			return e.client, true
		}
	}
	return nil, false
}

// All lists every client (default first) for startup probes and logging.
func (p *Pool) All() []NamedClient {
	out := make([]NamedClient, 0, len(p.extras)+1)
	out = append(out, NamedClient{Name: "default", Client: p.defaultClient})
	for _, e := range p.extras {
		out = append(out, NamedClient{Name: e.name, Client: e.client})
	}
	return out
}

// ---- per-request client selection ----

type clientKey struct{}

// WithClient attaches the account client resolved for this request.
func WithClient(ctx context.Context, c *Client) context.Context {
	return context.WithValue(ctx, clientKey{}, c)
}

// ClientFromContext returns the client selected by the transport for this
// request. ok is false when no transport ran selection (stdio transport),
// in which case callers fall back to the registered default client.
func ClientFromContext(ctx context.Context) (*Client, bool) {
	c, ok := ctx.Value(clientKey{}).(*Client)
	return c, ok && c != nil
}
