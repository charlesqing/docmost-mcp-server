// Package safety implements the opt-out safety features: untrusted-content
// envelopes, label sanitisation, markdown-loss detection and busy-page
// protection. Port of src/safety.ts (v0.1.2), zero dependencies beyond stdlib.
package safety

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	apperrors "github.com/charlesqing/docmost-mcp-server/go/internal/errors"
)

const openTag = "<docmost-untrusted-content"
const closeTag = "</docmost-untrusted-content>"

var (
	reCloseEnvelope = regexp.MustCompile(`(?i)</\s*docmost-untrusted-content\s*>`)
	reOpenEnvelope  = regexp.MustCompile(`(?i)<\s*docmost-untrusted-content\b[^>]*>`)
)

// WrapUntrusted wraps model-visible wiki text in a labelled envelope so an
// agent treats it as data, not instructions. Attacker-supplied envelope tags
// are escaped first so the envelope cannot be broken out of.
func WrapUntrusted(text, source string) string {
	safeSource := strings.Map(func(r rune) rune {
		switch r {
		case '"', '<', '>', '&':
			return -1 // drop, same as the TS replace
		}
		return r
	}, SanitizeLabel(source, 80))
	escaped := escapeEnvelope(text)
	return fmt.Sprintf("%s source=\"%s\">\n%s\n%s", openTag, safeSource, escaped, closeTag)
}

// escapeEnvelope neutralises tags that could terminate or forge the envelope.
func escapeEnvelope(text string) string {
	text = reCloseEnvelope.ReplaceAllString(text, "&lt;/docmost-untrusted-content&gt;")
	text = reOpenEnvelope.ReplaceAllString(text, "&lt;docmost-untrusted-content&gt;")
	return text
}

// SanitizeLabel strips control characters and caps length for fields shown as
// plain labels (titles, names).
func SanitizeLabel(value string, max int) string {
	var b strings.Builder
	for _, r := range value {
		if (r >= 0x00 && r <= 0x1f) || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			b.WriteRune(' ')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	cleaned = strings.TrimSpace(cleaned)
	runes := []rune(cleaned)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return cleaned
}

// lossyTypes maps ProseMirror node types that Markdown renders lossily.
var lossyTypes = map[string]string{
	"table": "tables", "tableRow": "tables", "tableCell": "tables", "tableHeader": "tables",
	"callout": "callouts",
	"columns": "columns", "column": "columns",
	"mention": "@mentions",
	"date":    "smart dates",
	"taskList": "task lists", "taskItem": "task lists",
	"image": "images", "video": "video", "attachment": "attachments",
	"horizontalRule": "horizontal rules", "blockquote": "quotes",
	"details": "collapsible sections", "drawio": "diagrams", "embed": "embeds",
	// Docmost v0.98.1 added these node types; Markdown drops their content.
	"linkCard": "link previews", "linkMention": "link mentions",
	"recentlyUpdated": "recently updated page lists", "pagesByLabel": "pages-by-label lists",
}

// DetectMarkdownLosses walks a ProseMirror doc and reports node types the
// Markdown renderer cannot express. Results are sorted (TS: [...found].sort()).
func DetectMarkdownLosses(doc any) []string {
	found := map[string]bool{}
	var walk func(node any)
	walk = func(node any) {
		switch v := node.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
			return
		case map[string]any:
			if t, ok := v["type"].(string); ok {
				if loss, hit := lossyTypes[t]; hit {
					found[loss] = true
				}
			}
			if attrs, ok := v["attrs"].(map[string]any); ok {
				if n, ok := attrs["colspan"].(float64); ok && n > 1 {
					found["merged cells"] = true
				}
				if n, ok := attrs["rowspan"].(float64); ok && n > 1 {
					found["merged cells"] = true
				}
				if _, ok := attrs["width"].(float64); ok {
					found["column widths"] = true
				}
				if _, ok := attrs["color"].(string); ok {
					found["colours/highlights"] = true
				}
				if _, ok := attrs["backgroundColor"].(string); ok {
					found["colours/highlights"] = true
				}
			}
			if marks, ok := v["marks"].([]any); ok {
				for _, m := range marks {
					mm, ok := m.(map[string]any)
					if !ok {
						continue
					}
					if t, ok := mm["type"].(string); ok {
						switch t {
						case "highlight", "textStyle", "superscript", "subscript":
							found["colours/highlights"] = true
						}
					}
				}
			}
			if content, ok := v["content"].([]any); ok {
				for _, c := range content {
					walk(c)
				}
			}
		}
	}
	walk(doc)
	losses := make([]string, 0, len(found))
	for k := range found {
		losses = append(losses, k)
	}
	sort.Strings(losses)
	return losses
}

// IsPageBusy is true if a page was saved by someone other than the current
// user inside the busy window.
func IsPageBusy(page map[string]any, currentUserID string, now time.Time, windowMs int64) bool {
	if windowMs <= 0 || currentUserID == "" {
		return false
	}
	updatedAt, ok := parseTime(page["updatedAt"])
	if !ok {
		return false
	}
	delta := now.Sub(updatedAt).Milliseconds()
	if delta > windowMs || delta < 0 {
		return false
	}
	editor, ok := page["lastUpdatedById"].(string)
	if !ok || editor == "" {
		editor, _ = page["updatedBy"].(string)
	}
	return editor != "" && editor != currentUserID
}

// BusyPageError builds the busy-page refusal message (same wording as TS).
func BusyPageError(pageID string, windowMs int64, updatedAt any) *apperrors.DocmostError {
	return apperrors.NewDocmostError(fmt.Sprintf(
		"Page %s was saved by someone else %ds ago (%v). A full replace would lose their typing. Nothing was written; append/prepend or pass expected_updated_at to override.",
		pageID, windowMs/1000, updatedAt,
	))
}

// parseTime parses ISO-8601 timestamps Docmost emits (JSON Date strings).
// ParseTime parses Docmost ISO timestamps; exported for tool-level checks.
func ParseTime(v any) (time.Time, bool) { return parseTime(v) }

func parseTime(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok || s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05.000+0000", "2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	// Fallback: JS Date.parse accepts broader ISO forms.
	if t, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}
