package core

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
)

func poolCfg(t *testing.T, accounts []config.Account) config.Config {
	t.Helper()
	return config.Config{
		BaseURL:     "http://docmost.example.com",
		Email:       "main@x.com",
		Password:    "main-pass",
		SessionPath: filepath.Join(t.TempDir(), "session.json"),
		Accounts:    accounts,
	}
}

func TestNewPoolIsolation(t *testing.T) {
	cfg := poolCfg(t, []config.Account{
		{Name: "alice", Token: "tok-a", Email: "a@x.com", Password: "pa"},
		{Token: "tok-b", AuthToken: "jwt-b"},
	})
	p := NewPool(cfg)

	if p.Default().ReadOnly() != cfg.ReadOnly {
		t.Error("default client lost config")
	}
	if got := p.Count(); got != 2 {
		t.Fatalf("Count = %d, want 2", got)
	}

	all := p.All()
	if len(all) != 3 || all[0].Name != "default" || all[1].Name != "alice" || all[2].Name != "account2" {
		t.Fatalf("All names = %v", all)
	}

	// Each extra client must carry its own credentials.
	alice := all[1].Client
	bob := all[2].Client
	if alice == p.Default() || bob == p.Default() || alice == bob {
		t.Fatal("account clients must be distinct instances")
	}

	// Session files must never collide across accounts.
	wantAlice := filepath.Join(filepath.Dir(cfg.SessionPath), "session-alice.json")
	wantBob := filepath.Join(filepath.Dir(cfg.SessionPath), "session-account2.json")
	if alice.config.SessionPath != wantAlice {
		t.Errorf("alice session path = %q, want %q", alice.config.SessionPath, wantAlice)
	}
	if bob.config.SessionPath != wantBob {
		t.Errorf("bob session path = %q, want %q", bob.config.SessionPath, wantBob)
	}
}

// Chinese account names are supported (production uses Chinese remarks); they
// only need to survive session-file derivation and logging.
func TestNewPoolChineseName(t *testing.T) {
	cfg := poolCfg(t, []config.Account{
		{Name: "张三", Token: "tok-a", Email: "a@x.com", Password: "pa"},
	})
	p := NewPool(cfg)

	all := p.All()
	if all[1].Name != "张三" {
		t.Fatalf("account name = %q, want 张三", all[1].Name)
	}
	want := filepath.Join(filepath.Dir(cfg.SessionPath), "session-张三.json")
	if all[1].Client.config.SessionPath != want {
		t.Errorf("session path = %q, want %q", all[1].Client.config.SessionPath, want)
	}
}

func TestNewPoolSessionPathOverride(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom-session.json")
	cfg := poolCfg(t, []config.Account{{Token: "tok", AuthToken: "jwt", SessionPath: custom}})
	p := NewPool(cfg)
	if got := p.All()[1].Client.config.SessionPath; got != custom {
		t.Errorf("session_path override = %q, want %q", got, custom)
	}
}

func TestPoolByToken(t *testing.T) {
	cfg := poolCfg(t, []config.Account{
		{Name: "alice", Token: "tok-a", Email: "a@x.com", Password: "pa"},
		{Name: "bob", Token: "tok-b", AuthToken: "jwt-b"},
	})
	p := NewPool(cfg)

	if c, ok := p.ByToken("tok-a"); !ok || c != p.All()[1].Client {
		t.Error("tok-a did not resolve to alice's client")
	}
	if c, ok := p.ByToken("tok-b"); !ok || c != p.All()[2].Client {
		t.Error("tok-b did not resolve to bob's client")
	}
	// Prefix and near-miss tokens must not match.
	for _, bad := range []string{"tok-", "tok-a ", "tok-aX", "", "tok-ab"} {
		if c, ok := p.ByToken(bad); ok {
			t.Errorf("token %q matched a client %v", bad, c != nil)
		}
	}
}

func TestPoolContext(t *testing.T) {
	cfg := poolCfg(t, []config.Account{{Name: "alice", Token: "t", Email: "a@x.com", Password: "pa"}})
	p := NewPool(cfg)

	// No selection: ok=false so callers fall back to the default client.
	if _, ok := ClientFromContext(context.Background()); ok {
		t.Error("empty context should not carry a client")
	}

	ctx := WithClient(context.Background(), p.All()[1].Client)
	got, ok := ClientFromContext(ctx)
	if !ok || got != p.All()[1].Client {
		t.Error("WithClient/ClientFromContext round-trip failed")
	}
}
