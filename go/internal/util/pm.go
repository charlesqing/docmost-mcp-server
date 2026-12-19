package util

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	apperrors "github.com/charlesqing/docmost-mcp-server/go/internal/errors"
)

// This file ports the ProseMirror → Markdown renderer from src/util.ts
// (renderPm / applyMarks / outline / findSection). Behaviour must stay
// byte-compatible so fixture tests can be shared with the TS suite.

var (
	reTrimHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reCollapseNL  = regexp.MustCompile(`\n{3,}`)
)

// ProseMirrorToMarkdown renders a PM doc (or JSON string of one) to Markdown.
func ProseMirrorToMarkdown(value any) string {
	return strings.TrimRight(reCollapseNL.ReplaceAllString(renderPM(value), "\n\n"), " \t\n\r")
}

func renderPM(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed != "" && (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) {
			var parsed any
			if err := json.Unmarshal([]byte(v), &parsed); err == nil {
				return renderPM(parsed)
			}
		}
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, node := range v {
			s := renderPM(node)
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n\n")
	case map[string]any:
		return renderNode(v)
	case float64, int, int64, bool:
		return fmt.Sprintf("%v", v)
	default:
		if v == nil {
			return ""
		}
		return fmt.Sprintf("%v", v)
	}
}

func renderNode(node Json) string {
	attrs := getMap(node, "attrs")
	children := getArray(node, "content")
	switch node["type"] {
	case "text":
		if text, ok := node["text"].(string); ok {
			return applyMarks(text, node["marks"])
		}
		return ""
	case "hardBreak":
		return "\n"
	case "mention":
		label, ok := attrs["label"].(string)
		if !ok || label == "" {
			label = "mention"
		}
		return "@" + label
	case "heading":
		level := 1
		if f, ok := attrs["level"].(float64); ok {
			level = int(f)
		}
		if level < 1 {
			level = 1
		}
		if level > 6 {
			level = 6
		}
		var b strings.Builder
		b.WriteString(strings.Repeat("#", level))
		b.WriteString(" ")
		for _, child := range children {
			b.WriteString(renderPM(child))
		}
		return b.String()
	case "paragraph":
		var b strings.Builder
		for _, child := range children {
			b.WriteString(renderPM(child))
		}
		return b.String()
	case "codeBlock":
		language, _ := attrs["language"].(string)
		var b strings.Builder
		for _, child := range children {
			b.WriteString(renderPM(child))
		}
		return "```" + language + "\n" + b.String() + "\n```"
	case "bulletList":
		parts := make([]string, 0, len(children))
		for _, item := range children {
			parts = append(parts, "- "+listItemMarkdown(item))
		}
		return strings.Join(parts, "\n")
	case "orderedList":
		parts := make([]string, 0, len(children))
		for i, item := range children {
			parts = append(parts, fmt.Sprintf("%d. %s", i+1, listItemMarkdown(item)))
		}
		return strings.Join(parts, "\n")
	case "listItem", "doc":
		joiner := "\n"
		if node["type"] == "doc" {
			joiner = "\n\n"
		}
		parts := make([]string, 0, len(children))
		for _, child := range children {
			s := renderPM(child)
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, joiner)
	default:
		var b strings.Builder
		for _, child := range children {
			b.WriteString(renderPM(child))
		}
		return b.String()
	}
}

func listItemMarkdown(item any) string {
	return strings.TrimSpace(reCollapseOne.ReplaceAllString(renderPM(item), " "))
}

var reCollapseOne = regexp.MustCompile(`\n+`)

func applyMarks(text string, marks any) string {
	list, ok := marks.([]any)
	if !ok {
		return text
	}
	result := text
	for _, mark := range list {
		m, ok := mark.(map[string]any)
		if !ok {
			continue
		}
		switch m["type"] {
		case "code":
			result = "`" + result + "`"
		case "bold", "strong":
			result = "**" + result + "**"
		case "italic", "em":
			result = "*" + result + "*"
		case "link":
			href := ""
			if attrs, ok := m["attrs"].(map[string]any); ok {
				href, _ = attrs["href"].(string)
			}
			result = "[" + result + "](" + href + ")"
		}
	}
	return result
}

// NodeText extracts the plain text of a node (TS nodeText).
func NodeText(node any) string {
	n, ok := node.(map[string]any)
	if !ok {
		return ""
	}
	if text, ok := n["text"].(string); ok {
		return text
	}
	if content, ok := n["content"].([]any); ok {
		parts := make([]string, 0, len(content))
		for _, c := range content {
			parts = append(parts, NodeText(c))
		}
		return strings.Join(parts, "")
	}
	return ""
}

func topLevel(doc Json) []any {
	if content, ok := doc["content"].([]any); ok {
		return content
	}
	return nil
}

func headingLevel(node any) int {
	n, ok := node.(map[string]any)
	if !ok || n["type"] != "heading" {
		return 0
	}
	attrs := getMap(n, "attrs")
	if f, ok := attrs["level"].(float64); ok {
		return int(f)
	}
	return 1
}

func getMap(node Json, key string) Json {
	m, _ := node[key].(map[string]any)
	return m
}

func getArray(node Json, key string) []any {
	a, _ := node[key].([]any)
	return a
}

// Heading describes a top-level heading and its character offset in the
// rendered Markdown (so get_page can page to it).
type Heading struct {
	Level  int    `json:"level"`
	Text   string `json:"text"`
	Offset int    `json:"offset"`
}

// Outline lists top-level headings with offsets, single-pass O(n).
func Outline(doc Json) []Heading {
	blocks := topLevel(doc)
	found := []Heading{}
	offset := 0
	for _, node := range blocks {
		level := headingLevel(node)
		if level != 0 {
			// TS: offset is 0 at i==0, so `i === 0 ? 0 : offset` == offset.
			found = append(found, Heading{
				Level:  level,
				Text:   strings.TrimSpace(NodeText(node)),
				Offset: offset,
			})
		}
		offset += len(renderPM(node)) + 2
	}
	return found
}

func norm(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// SectionRange is a [start,end) block range (TS SectionRange).
type SectionRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// FindSection locates one top-level section by heading text. "Text" matches
// any level; "## Text" pins the level. The section runs to the next heading
// of the same or higher level.
func FindSection(doc Json, heading string) (SectionRange, error) {
	pin := reTrimHeading.FindStringSubmatch(strings.TrimSpace(heading))
	var level int
	if pin != nil {
		level = len(pin[1])
	}
	wanted := norm(heading)
	if pin != nil {
		wanted = norm(pin[2])
	}
	blocks := topLevel(doc)
	var hits []int
	for i, node := range blocks {
		l := headingLevel(node)
		if l != 0 && (level == 0 || l == level) && norm(NodeText(node)) == wanted {
			hits = append(hits, i)
		}
	}
	if len(hits) == 0 {
		var names []string
		for _, node := range blocks {
			if l := headingLevel(node); l != 0 {
				names = append(names, fmt.Sprintf("\"%s %s\"", strings.Repeat("#", l), strings.TrimSpace(NodeText(node))))
			}
		}
		shown := names
		if len(shown) > 30 {
			shown = names[:30]
		}
		joined := strings.Join(shown, ", ")
		if joined == "" {
			joined = "none"
		}
		return SectionRange{}, errDocmost("Heading not found: \"%s\". Headings on this page: %s", heading, joined)
	}
	if len(hits) > 1 {
		var where []string
		for _, i := range hits {
			where = append(where, fmt.Sprintf("level %d", headingLevel(blocks[i])))
		}
		return SectionRange{}, errDocmost(
			"Heading \"%s\" matches %d sections (%s). Pin the level with \"## %s\" or use replace_text.",
			heading, len(hits), strings.Join(where, ", "), heading)
	}
	start := hits[0]
	startLevel := headingLevel(blocks[start])
	end := start + 1
	for end < len(blocks) {
		l := headingLevel(blocks[end])
		if l != 0 && l <= startLevel {
			break
		}
		end++
	}
	return SectionRange{Start: start, End: end}, nil
}

// errDocmost builds an errors.DocmostError (TS DocmostError).
func errDocmost(format string, args ...any) error {
	return apperrors.NewDocmostError(fmt.Sprintf(format, args...))
}

// SectionToMarkdown renders a block range back to Markdown.
func SectionToMarkdown(doc Json, r SectionRange) string {
	blocks := topLevel(doc)
	if r.Start < 0 {
		r.Start = 0
	}
	if r.End > len(blocks) {
		r.End = len(blocks)
	}
	if r.Start >= r.End {
		return ""
	}
	return ProseMirrorToMarkdown(map[string]any{"type": "doc", "content": blocks[r.Start:r.End]})
}
