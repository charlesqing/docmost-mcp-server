package config

import (
	"os"
	"path/filepath"
	"testing"
)

// unsetFor removes the given keys from the process environment for the
// duration of the test and restores their previous state afterwards.
func unsetFor(t *testing.T, keys ...string) {
	t.Helper()
	type saved struct {
		key   string
		value string
		exist bool
	}
	var prior []saved
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		prior = append(prior, saved{k, v, ok})
		os.Unsetenv(k)
	}
	t.Cleanup(func() {
		for _, s := range prior {
			if s.exist {
				os.Setenv(s.key, s.value)
			} else {
				os.Unsetenv(s.key)
			}
		}
	})
}

func TestApplyDotEnvLoadsWorkingDirectoryFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	unsetFor(t, "DOCMOST_URL", "DOCMOST_EMAIL", "DOCMOST_PASSWORD", "DOCMOST_HTTP_TOKEN", "DOCMOST_CONFIG_FILE")

	if err := os.WriteFile(".env", []byte(
		"# comment\nDOCMOST_URL=http://example.test:3000\nexport DOCMOST_EMAIL=user@example.test\nDOCMOST_PASSWORD='s3cret pass'\nDOCMOST_HTTP_TOKEN=\"tok-123\"\n\nBAD LINE WITHOUT EQUALS\n=NOKEY\n"),
		0o600); err != nil {
		t.Fatal(err)
	}

	got := ApplyDotEnv()
	if got != ".env" {
		t.Fatalf("expected .env applied, got %q", got)
	}
	for key, want := range map[string]string{
		"DOCMOST_URL":       "http://example.test:3000",
		"DOCMOST_EMAIL":     "user@example.test", // export prefix stripped
		"DOCMOST_PASSWORD":  "s3cret pass",       // single quotes stripped
		"DOCMOST_HTTP_TOKEN": "tok-123",          // double quotes stripped
	} {
		if v := os.Getenv(key); v != want {
			t.Errorf("%s = %q, want %q", key, v, want)
		}
	}
}

func TestApplyDotEnvProcessEnvWins(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	unsetFor(t, "DOCMOST_EMAIL", "DOCMOST_CONFIG_FILE")
	t.Setenv("DOCMOST_URL", "http://from-process:3000")

	if err := os.WriteFile(".env", []byte("DOCMOST_URL=http://from-file:3000\nDOCMOST_EMAIL=file@example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ApplyDotEnv()
	if v := os.Getenv("DOCMOST_URL"); v != "http://from-process:3000" {
		t.Errorf("process env must win: DOCMOST_URL = %q", v)
	}
	if v := os.Getenv("DOCMOST_EMAIL"); v != "file@example.test" {
		t.Errorf("file value should fill unset keys: DOCMOST_EMAIL = %q", v)
	}
}

func TestApplyDotEnvExplicitConfigFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	other := filepath.Join(dir, "custom.env")
	if err := os.WriteFile(other, []byte("DOCMOST_PASSWORD=from-custom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unsetFor(t, "DOCMOST_PASSWORD")
	t.Setenv("DOCMOST_CONFIG_FILE", other)

	got := ApplyDotEnv()
	if got != other {
		t.Fatalf("expected explicit path, got %q", got)
	}
	if v := os.Getenv("DOCMOST_PASSWORD"); v != "from-custom" {
		t.Errorf("DOCMOST_PASSWORD = %q, want from-custom", v)
	}
}

func TestApplyDotEnvNoFileReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	unsetFor(t, "DOCMOST_CONFIG_FILE")

	if got := ApplyDotEnv(); got != "" {
		t.Fatalf("expected empty path with no dotenv file, got %q", got)
	}
}

func TestApplyDotEnvDotEnvLocalFallback(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	unsetFor(t, "DOCMOST_EMAIL", "DOCMOST_CONFIG_FILE")
	if err := os.WriteFile(".env.local", []byte("DOCMOST_EMAIL=local@example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := ApplyDotEnv(); got != ".env.local" {
		t.Fatalf("expected .env.local fallback, got %q", got)
	}
	if v := os.Getenv("DOCMOST_EMAIL"); v != "local@example.test" {
		t.Errorf("DOCMOST_EMAIL = %q, want local@example.test", v)
	}
}
