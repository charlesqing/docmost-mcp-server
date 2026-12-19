// Package util holds JSON helpers, ProseMirror conversion, section editing
// and small shared algorithms. Port of src/util.ts (v0.1.2).
package util

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Json mirrors the TS `Json` alias: a dynamic object.
type Json = map[string]any

// Unwrap peels { data, success/status } envelopes.
func Unwrap(payload any) any {
	record, ok := payload.(map[string]any)
	if !ok {
		return payload
	}
	if _, hasData := record["data"]; hasData {
		success := record["success"]
		_, hasStatus := record["status"]
		if success == true || hasStatus {
			return record["data"]
		}
	}
	return payload
}

// AsItems normalises list payloads into {items, meta?}.
type Items struct {
	Items []any `json:"items"`
	Meta  Json  `json:"meta,omitempty"`
}

func AsItems(payload any) Items {
	data := Unwrap(payload)
	switch v := data.(type) {
	case []any:
		return Items{Items: v}
	case map[string]any:
		if items, ok := v["items"].([]any); ok {
			meta, _ := v["meta"].(map[string]any)
			return Items{Items: items, Meta: meta}
		}
		if inner, ok := v["data"].(map[string]any); ok {
			if items, ok := inner["items"].([]any); ok {
				meta, _ := inner["meta"].(map[string]any)
				return Items{Items: items, Meta: meta}
			}
			if arr, ok := inner["data"].([]any); ok {
				return Items{Items: arr}
			}
		}
	}
	if data == nil {
		return Items{Items: []any{}}
	}
	return Items{Items: []any{data}}
}

var reVersion = regexp.MustCompile(`^\d+\.\d+`)
var reLeadingV = regexp.MustCompile(`^v`)

// ParseVersion extracts a version string from unknown payloads.
func ParseVersion(input any) string {
	input = Unwrap(input)
	if s, ok := input.(string); ok {
		trimmed := strings.TrimSpace(s)
		trimmed = reLeadingV.ReplaceAllString(trimmed, "")
		if reVersion.MatchString(trimmed) {
			return trimmed
		}
		return ""
	}
	record, ok := input.(map[string]any)
	if !ok {
		return ""
	}
	recordAny := any(record)
	for _, key := range []string{"currentVersion", "version", "releaseVersion", "appVersion", "release"} {
		if s, ok := getStr(recordAny, key); ok && s != "" {
			return reLeadingV.ReplaceAllString(s, "")
		}
	}
	if plan, ok := record["plan"].(map[string]any); ok {
		if s, ok := plan["version"].(string); ok && s != "" {
			return reLeadingV.ReplaceAllString(s, "")
		}
	}
	return ""
}

func getStr(v any, key string) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	s, ok := m[key].(string)
	return s, ok
}

// CompareSemver compares dotted version strings numerically (missing parts = 0).
func CompareSemver(a, b string) int {
	pa := semverParts(a)
	pb := semverParts(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

func semverParts(s string) []int {
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	re := regexp.MustCompile(`^\d+`)
	for _, p := range parts {
		m := re.FindString(p)
		if m == "" {
			out = append(out, 0)
			continue
		}
		n, _ := strconv.Atoi(m)
		out = append(out, n)
	}
	return out
}

// DecodeJWTExpiry returns the token's exp claim in milliseconds since epoch.
func DecodeJWTExpiry(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 || parts[1] == "" {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0
	}
	if exp, ok := claims["exp"].(float64); ok {
		return int64(exp * 1000)
	}
	return 0
}

func asRecord(v any) Json {
	m, ok := v.(map[string]any)
	if !ok {
		return Json{}
	}
	return m
}

// Pick builds an object with only the listed keys (missing keys present as nil).
func Pick(v any, keys []string) Json {
	rec := asRecord(v)
	out := Json{}
	for _, k := range keys {
		out[k] = rec[k]
	}
	return out
}

// Omit builds a copy of the object without the listed keys.
func Omit(v any, keys []string) Json {
	rec := asRecord(v)
	out := Json{}
	for k, val := range rec {
		skip := false
		for _, key := range keys {
			if k == key {
				skip = true
				break
			}
		}
		if !skip {
			out[k] = val
		}
	}
	return out
}

// SlimPage is the default list item shape.
func SlimPage(page any) Json {
	return Pick(page, []string{"id", "slugId", "title", "icon", "parentPageId", "hasChildren", "updatedAt"})
}

// PageAck is the default result of a write.
func PageAck(page any) Json {
	return Pick(page, []string{"id", "slugId", "title", "updatedAt"})
}

// PageSummary is the verbose variant.
func PageSummary(page any) any {
	rec, ok := page.(map[string]any)
	if !ok {
		return map[string]any{"page": page}
	}
	keys := []string{"id", "slugId", "title", "icon", "spaceId", "parentPageId", "position",
		"createdAt", "updatedAt", "creatorId", "lastUpdatedById", "hasChildren", "permissions", "space"}
	out := Json{}
	for _, k := range keys {
		out[k] = rec[k]
	}
	return out
}

// MarshalOmitNull marshals data with null object fields omitted while array
// slots keep their position (matching the TS JSON.stringify replacer).
func MarshalOmitNull(data any) ([]byte, error) {
	cleaned := omitNull(data)
	return json.Marshal(cleaned)
}

func omitNull(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if val == nil {
				continue
			}
			out[k] = omitNull(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = omitNull(val)
		}
		return out
	default:
		return v
	}
}

// TextResult serialises tool output the way TS textResult does: strings pass
// through, everything else is compact JSON with null object fields omitted.
func TextResult(data any) string {
	if s, ok := data.(string); ok {
		return s
	}
	b, err := MarshalOmitNull(data)
	if err != nil {
		return fmt.Sprintf("%v", data)
	}
	return string(b)
}

// Slugify converts a title to a URL slug (2+ chars, else timestamp fallback).
func Slugify(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	slug := b.String()
	slug = strings.Trim(slug, "-")
	if len(slug) > 100 {
		slug = slug[:100]
	}
	slug = strings.Trim(slug, "-")
	if len(slug) >= 2 {
		return slug
	}
	return "space-" + strconv.FormatInt(time.Now().Unix(), 36)
}

// NormalizeLabel normalises a label name (lowercase, hyphens, restricted set).
func NormalizeLabel(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range lower {
		switch {
		case r == ' ' || r == '\t' || r == '\n':
			b.WriteRune('-')
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '~' || r == '-':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SortStrings is a tiny helper for deterministic output.
func SortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
