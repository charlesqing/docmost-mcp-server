package util

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// SessionFile is the persisted login token cache (TS SessionFile).
type SessionFile struct {
	BaseURL   string `json:"baseUrl"`
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
}

// ReadSession returns a cached token for baseUrl, or "" when missing/mismatched/expired.
func ReadSession(path, baseURL string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var session SessionFile
	if err := json.Unmarshal(raw, &session); err != nil {
		return ""
	}
	if session.BaseURL != baseURL || session.Token == "" {
		return ""
	}
	// TS: expiresAt && expiresAt < Date.now() + 60_000 → stale.
	if session.ExpiresAt != 0 && session.ExpiresAt < nowMillis()+60_000 {
		return ""
	}
	return session.Token
}

// WriteSession persists the token cache with restrictive permissions.
func WriteSession(path string, session SessionFile) error {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
