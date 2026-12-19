package config

import (
	"bufio"
	"os"
	"strings"
)

// ApplyDotEnv loads the first dotenv file it finds and injects its values
// into the process environment for keys that are NOT already set, so real
// environment variables always win. Resolution order:
//
//  1. DOCMOST_CONFIG_FILE (process environment only — a path inside a dotenv
//     file would be circular)
//  2. .env in the working directory (the copy of .env.example shipped in
//     release archives)
//  3. .env.local in the working directory (machine-local override)
//
// Parsing is lenient: blank lines, comments (#), an optional "export "
// prefix and single/double-quoted values are supported; malformed lines are
// skipped instead of failing startup. Returns the file that was applied, or
// "" when none exists. Never fails.
func ApplyDotEnv() string {
	path := resolveDotEnvPath()
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue // malformed line: skip, never fail startup
		}
		key = strings.TrimSpace(key)
		value = stripQuotes(strings.TrimSpace(value))
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
	return path
}

func resolveDotEnvPath() string {
	if p := strings.TrimSpace(os.Getenv("DOCMOST_CONFIG_FILE")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	for _, name := range []string{".env", ".env.local"} {
		if _, err := os.Stat(name); err == nil {
			return name
		}
	}
	return ""
}

func stripQuotes(s string) string {
	if len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if (first == '\'' || first == '"') && first == last {
			return s[1 : len(s)-1]
		}
	}
	return s
}
