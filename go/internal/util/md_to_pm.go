package util

import (
	"math/rand"
	"regexp"
	"strings"
)

// This file ports the small Markdown → ProseMirror converter (TS
// markdownToProseMirror / inlineNodes / markdownToBlocks). It only supports
// the restricted syntax the write tools accept; anything else is refused,
// never mangled.

var (
	reFenceOpen    = regexp.MustCompile("^```")
	reMdHeading    = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reBullet       = regexp.MustCompile(`^\s*[-*+]\s+`)
	reOrdered      = regexp.MustCompile(`^\s*\d+[.)]\s+`)
	reInlineTokens = regexp.MustCompile("(`[^`]+`|\\*\\*[^*]+\\*\\*|\\*[^*]+\\*|\\[([^\\]]+)\\]\\(([^)]+)\\))")
	reSchemeLink   = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)
)

// MarkdownToProseMirror converts the supported Markdown subset to a PM doc.
func MarkdownToProseMirror(markdown string) Json {
	text := strings.ReplaceAll(markdown, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	var blocks []any
	i := 0
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}

		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "```") {
			language := strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(line, " \t"), "```"))
			var body []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimLeft(lines[i], " \t"), "```") {
				body = append(body, lines[i])
				i++
			}
			if i < len(lines) {
				i++
			}
			block := Json{"type": "codeBlock"}
			if language != "" {
				block["attrs"] = Json{"language": language}
			}
			if len(body) > 0 {
				block["content"] = []any{Json{"type": "text", "text": strings.Join(body, "\n")}}
			} else {
				block["content"] = []any{}
			}
			blocks = append(blocks, block)
			continue
		}

		if m := reMdHeading.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			blocks = append(blocks, Json{
				"type":    "heading",
				"attrs":   Json{"level": float64(level)},
				"content": inlineNodes(m[2]),
			})
			i++
			continue
		}

		if reBullet.MatchString(line) {
			var items []any
			for i < len(lines) && reBullet.MatchString(lines[i]) {
				content := reBullet.ReplaceAllString(lines[i], "")
				items = append(items, listItemPM(inlineNodes(content)))
				i++
			}
			blocks = append(blocks, Json{"type": "bulletList", "content": items})
			continue
		}

		if reOrdered.MatchString(line) {
			var items []any
			for i < len(lines) && reOrdered.MatchString(lines[i]) {
				content := reOrdered.ReplaceAllString(lines[i], "")
				items = append(items, listItemPM(inlineNodes(content)))
				i++
			}
			blocks = append(blocks, Json{"type": "orderedList", "content": items})
			continue
		}

		var paragraph []string
		for i < len(lines) {
			l := lines[i]
			if strings.TrimSpace(l) == "" ||
				reMdHeading.MatchString(l) ||
				strings.HasPrefix(strings.TrimLeft(l, " \t"), "```") ||
				reBullet.MatchString(l) ||
				reOrdered.MatchString(l) {
				break
			}
			paragraph = append(paragraph, l)
			i++
		}
		blocks = append(blocks, Json{
			"type":    "paragraph",
			"content": inlineNodes(strings.Join(paragraph, " ")),
		})
	}

	if len(blocks) == 0 {
		blocks = []any{Json{"type": "paragraph"}}
	}
	return Json{"type": "doc", "content": blocks}
}

func listItemPM(inline []any) Json {
	return Json{
		"type":    "listItem",
		"content": []any{Json{"type": "paragraph", "content": inline}},
	}
}

// safeLinkHref keeps only http(s)/mailto schemes (TS safeLinkHref).
func safeLinkHref(href string) string {
	value := strings.TrimSpace(href)
	if reSchemeLink.MatchString(value) {
		lower := strings.ToLower(value)
		if !strings.HasPrefix(lower, "https:") && !strings.HasPrefix(lower, "http:") && !strings.HasPrefix(lower, "mailto:") {
			return ""
		}
	}
	return value
}

// inlineNodes parses the inline token subset: `code`, **bold**, *italic*,
// [text](href). Plain runs become text nodes.
func inlineNodes(text string) []any {
	var nodes []any
	matches := reInlineTokens.FindAllStringSubmatchIndex(text, -1)
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		if start > last {
			nodes = append(nodes, Json{"type": "text", "text": text[last:start]})
		}
		token := text[start:end]
		switch {
		case strings.HasPrefix(token, "`"):
			nodes = append(nodes, Json{"type": "text", "text": token[1 : len(token)-1], "marks": []any{Json{"type": "code"}}})
		case strings.HasPrefix(token, "**"):
			nodes = append(nodes, Json{"type": "text", "text": token[2 : len(token)-2], "marks": []any{Json{"type": "bold"}}})
		case strings.HasPrefix(token, "["):
			linkText := token
			if m[4] != -1 {
				linkText = text[m[4]:m[5]]
			}
			href := ""
			if m[6] != -1 {
				href = safeLinkHref(text[m[6]:m[7]])
			}
			nodes = append(nodes, Json{
				"type":  "text",
				"text":  linkText,
				"marks": []any{Json{"type": "link", "attrs": Json{"href": href}}},
			})
		default:
			nodes = append(nodes, Json{"type": "text", "text": token[1 : len(token)-1], "marks": []any{Json{"type": "italic"}}})
		}
		last = end
	}
	if last < len(text) {
		nodes = append(nodes, Json{"type": "text", "text": text[last:]})
	}
	// Drop empty text nodes but keep non-text nodes (TS filter).
	out := make([]any, 0, len(nodes))
	for _, n := range nodes {
		nn, ok := n.(Json)
		if !ok {
			out = append(out, n)
			continue
		}
		if t, isText := nn["text"].(string); isText && t == "" {
			continue
		}
		out = append(out, n)
	}
	return out
}

// unsupportedSyntax mirrors the UNSUPPORTED table; the horizontal rule check
// is hand-rolled because RE2 has no backreferences.
var unsupportedSyntax = []struct {
	name string
	re   *regexp.Regexp
}{
	{"table", regexp.MustCompile(`^\s*\|.*\|\s*$`)},
	{"blockquote", regexp.MustCompile(`^\s*>`)},
	{"callout", regexp.MustCompile(`^\s*:::`)},
	{"task list", regexp.MustCompile(`^\s*[-*+]\s+\[[ xX]\]\s`)},
	{"nested list", regexp.MustCompile(`^\s{2,}([-*+]|\d+[.)])\s`)},
	{"image", regexp.MustCompile(`!\[[^\]]*\]\(`)},
}

func isHRuleLine(line string) bool {
	t := strings.TrimSpace(line)
	if len([]rune(t)) < 3 {
		return false
	}
	first := rune(t[0])
	if first != '-' && first != '*' && first != '_' {
		return false
	}
	for _, r := range t {
		if r != first && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

// MarkdownToBlocks converts new Markdown into PM blocks, refusing anything the
// converter cannot represent, and stamps fresh block ids.
func MarkdownToBlocks(markdown string) ([]any, error) {
	fenced := false
	normalized := strings.ReplaceAll(strings.ReplaceAll(markdown, "\r\n", "\n"), "\r", "\n")
	for i, line := range strings.Split(normalized, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "```") {
			fenced = !fenced
		} else if !fenced {
			for _, u := range unsupportedSyntax {
				if u.re.MatchString(line) {
					return nil, errDocmost(
						"Unsupported Markdown: %s (line %d). Section edits support headings, paragraphs, one-level bullet and numbered lists, fenced code, and bold, italic, code and links. Use replace_text to change text inside existing rich content.",
						u.name, i+1)
				}
			}
			if isHRuleLine(line) {
				return nil, errDocmost(
					"Unsupported Markdown: horizontal rule (line %d). Section edits support headings, paragraphs, one-level bullet and numbered lists, fenced code, and bold, italic, code and links. Use replace_text to change text inside existing rich content.",
					i+1)
			}
		}
	}
	doc := MarkdownToProseMirror(markdown)
	rawBlocks, _ := doc["content"].([]any)
	var blocks []any
	for _, b := range rawBlocks {
		bb, ok := b.(Json)
		if !ok {
			continue
		}
		if content, ok := bb["content"].([]any); ok && len(content) > 0 {
			blocks = append(blocks, bb)
		}
	}
	for _, b := range blocks {
		stampID(b.(Json))
	}
	return blocks, nil
}

// stampID gives paragraph/heading blocks a fresh 12-letter id (Docmost block id).
func stampID(node Json) {
	if node["type"] == "paragraph" || node["type"] == "heading" {
		attrs := getMap(node, "attrs")
		if attrs == nil {
			attrs = Json{}
		}
		newAttrs := Json{}
		for k, v := range attrs {
			newAttrs[k] = v
		}
		newAttrs["id"] = randomID()
		node["attrs"] = newAttrs
	}
	if content, ok := node["content"].([]any); ok {
		for _, c := range content {
			if cm, ok := c.(Json); ok {
				stampID(cm)
			}
		}
	}
}

func randomID() string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 12)
	for i := range b {
		b[i] = letters[rand.Intn(len(letters))]
	}
	return string(b)
}
