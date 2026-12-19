package util

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// This file ports the section-editing algorithms from src/util.ts:
// replaceTextInDoc, the section insert/replace/delete family, applyEdits,
// content slicing, export filename handling and fractional-position keys.

// MaxContentChars bounds a single get_page body (TS MAX_CONTENT_CHARS).
const MaxContentChars = 40000

// SliceContent pages long text (truncated/next_offset only while more remains).
func SliceContent(text string, offset, max int) Json {
	if max <= 0 {
		max = MaxContentChars
	}
	end := offset + max
	out := Json{"content": text[offset:min(end, len(text))], "total_chars": float64(len(text))}
	if end < len(text) {
		out["truncated"] = true
		out["next_offset"] = float64(end)
	}
	return out
}

func isTextNode(node any) bool {
	n, ok := node.(Json)
	return ok && n["type"] == "text"
}

// ReplaceTextInDoc replaces oldText inside single text-bearing blocks.
// A match can never span non-text inline nodes (they become U+FFFC).
func ReplaceTextInDoc(doc Json, oldText, newText string, all bool) (Json, int, error) {
	if oldText == "" {
		return nil, 0, errDocmost("old_text must not be empty")
	}
	next := DeepCopyJSON(doc).(Json)

	var blocks []Json
	var walk func(node Json)
	walk = func(node Json) {
		kids, _ := node["content"].([]any)
		hasText := false
		for _, k := range kids {
			if isTextNode(k) {
				hasText = true
				break
			}
		}
		if hasText {
			blocks = append(blocks, node)
		} else {
			for _, k := range kids {
				if km, ok := k.(Json); ok {
					walk(km)
				}
			}
		}
	}
	walk(next)

	// Non-text inline nodes (mentions, breaks) become U+FFFC so a match can
	// never span them. All offsets are rune-based so CJK text behaves like
	// the TS UTF-16 indexing on BMP characters.
	joined := func(node Json) []rune {
		kids, _ := node["content"].([]any)
		var b []rune
		for _, k := range kids {
			if km, ok := k.(Json); ok && km["type"] == "text" {
				if s, ok := km["text"].(string); ok {
					b = append(b, []rune(s)...)
					continue
				}
			}
			b = append(b, '￼') // U+FFFC object replacement char
		}
		return b
	}

	// Find every match offset per block; TS steps by oldText.length (no overlaps).
	oldRunes := []rune(oldText)
	hits := make([][]int, len(blocks))
	count := 0
	for bi, block := range blocks {
		text := joined(block)
		at := []int{}
		for i := indexOfRunes(text, oldRunes, 0); i >= 0; {
			at = append(at, i)
			n := indexOfRunes(text, oldRunes, i+len(oldRunes))
			if n < 0 {
				break
			}
			i = n
		}
		hits[bi] = at
		count += len(at)
	}
	if count == 0 {
		return nil, 0, errDocmost(
			"old_text not found. It must match exactly and sit inside one paragraph, heading or list item.")
	}
	if count > 1 && !all {
		var seen []string
		for bi := range blocks {
			if len(hits[bi]) > 0 {
				r := joined(blocks[bi])
				if len(r) > 60 {
					r = r[:60]
				}
				seen = append(seen, "\""+string(r)+"\"")
				if len(seen) >= 3 {
					break
				}
			}
		}
		return nil, 0, errDocmost(
			"old_text matches %d places (in %s). Add surrounding text to make it unique, or set replace_all.",
			count, strings.Join(seen, ", "))
	}

	// Replace from the last match backwards (TS [...hits].reverse()).
	for bi, block := range blocks {
		pos := hits[bi]
		for k := len(pos) - 1; k >= 0; k-- {
			s := pos[k]
			e := s + len(oldRunes)
			cursor := 0
			placed := false
			kids, _ := block["content"].([]any)
			var out []any
			for _, kk := range kids {
				km, ok := kk.(Json)
				if !ok {
					out = append(out, kk)
					continue
				}
				isText := km["type"] == "text"
				length := 1
				var t []rune
				if isText {
					s, _ := km["text"].(string)
					t = []rune(s)
					length = len(t)
				}
				a := cursor
				cursor += length
				if !isText || cursor <= s || a >= e {
					out = append(out, km)
					continue
				}
				r := []rune(t)
				headEnd := max(0, min(s-a, len(r))) // JS slice clamps out-of-range indexes
				tailStart := max(0, min(e-a, len(r)))
				head := string(r[:headEnd])
				tail := string(r[tailStart:])
				text := head
				if !placed {
					text += newText
				}
				text += tail
				placed = true
				if text != "" {
					clone := Json{}
					for k2, v2 := range km {
						clone[k2] = v2
					}
					clone["text"] = text
					out = append(out, clone)
				}
			}
			block["content"] = out
		}
	}
	return next, count, nil
}

// indexOfRunes finds sub starting at or after from; -1 when absent.
func indexOfRunes(runes, sub []rune, from int) int {
	if from < 0 {
		from = 0
	}
	if len(sub) == 0 || from > len(runes)-len(sub) {
		return -1
	}
	for i := from; i <= len(runes)-len(sub); i++ {
		match := true
		for j := range sub {
			if runes[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// editBlocks applies a section change on a deep clone; panics carry the
// DocmostError which ApplyEdits recovers into a named failure.
func editBlocks(doc Json, heading string, change func(r SectionRange, blocks []any) (at, remove int, add []any)) Json {
	next := DeepCopyJSON(doc).(Json)
	r, err := FindSection(next, heading)
	if err != nil {
		panic(err)
	}
	blocks := topLevel(next)
	at, remove, add := change(r, blocks)
	if remove < 0 {
		remove = 0
	}
	if at > len(blocks) {
		at = len(blocks)
	}
	if at+remove > len(blocks) {
		remove = len(blocks) - at
	}
	next["content"] = splice(blocks, at, remove, add)
	return next
}

func splice(blocks []any, at, remove int, add []any) []any {
	out := make([]any, 0, len(blocks)-remove+len(add))
	out = append(out, blocks[:at]...)
	out = append(out, add...)
	out = append(out, blocks[at+remove:]...)
	return out
}

// ReplaceSection keeps the heading, replaces everything under it until the
// next heading of the same or higher level.
func ReplaceSection(doc Json, heading, markdown string) (out Json) {
	blocks, err := MarkdownToBlocks(markdown)
	mustNoErr(err)
	return editBlocks(doc, heading, func(r SectionRange, _ []any) (int, int, []any) {
		return r.Start + 1, r.End - r.Start - 1, blocks
	})
}

// InsertAfterSection inserts blocks after the section.
func InsertAfterSection(doc Json, heading, markdown string) (out Json) {
	if strings.TrimSpace(markdown) == "" {
		panic(errDocmost("markdown must not be empty for insert_after_section"))
	}
	blocks, err := MarkdownToBlocks(markdown)
	mustNoErr(err)
	return editBlocks(doc, heading, func(r SectionRange, _ []any) (int, int, []any) {
		return r.End, 0, blocks
	})
}

// InsertInSection inserts at the section start or the end of its own body
// (before its first subsection). Empty at means "end" (TS default parameter).
func InsertInSection(doc Json, heading, markdown, at string) (out Json) {
	if at == "" {
		at = "end"
	}
	if at != "start" && at != "end" {
		panic(errDocmost("at must be \"start\" or \"end\""))
	}
	if strings.TrimSpace(markdown) == "" {
		panic(errDocmost("markdown must not be empty for insert_in_section"))
	}
	blocks, err := MarkdownToBlocks(markdown)
	mustNoErr(err)
	return editBlocks(doc, heading, func(r SectionRange, blocksAll []any) (int, int, []any) {
		firstSub := -1
		for i := r.Start + 1; i < r.End; i++ {
			if headingLevel(blocksAll[i]) > 0 {
				firstSub = i
				break
			}
		}
		where := r.End
		if at == "start" {
			where = r.Start + 1
		} else if firstSub != -1 {
			where = firstSub
		}
		return where, 0, blocks
	})
}

// DeleteSection removes the heading and its body.
func DeleteSection(doc Json, heading string) Json {
	return editBlocks(doc, heading, func(r SectionRange, _ []any) (int, int, []any) {
		return r.Start, r.End - r.Start, nil
	})
}

// mustNoErr panics with the error; used inside edit-block helpers whose
// panics ApplyEdits converts into named failures.
func mustNoErr(err error) {
	if err != nil {
		panic(err)
	}
}

// PageEdit is one edit instruction (TS PageEdit).
type PageEdit struct {
	Mode       string `json:"mode"`
	OldText    string `json:"old_text,omitempty"`
	NewText    string `json:"new_text,omitempty"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
	Heading    string `json:"heading,omitempty"`
	Markdown   string `json:"markdown,omitempty"`
	At         string `json:"at,omitempty"`
}

// ApplyEdits applies edits in order, in memory. Any failure returns an error
// naming the edit, so the caller writes nothing.
func ApplyEdits(doc Json, edits []PageEdit) (result Json, applied []any, err error) {
	current := doc
	failed := false
	for i, edit := range edits {
		if failed {
			break
		}
		need := func(value, name string) (string, error) {
			if value == "" {
				return "", errDocmost("%s is required for %s", name, edit.Mode)
			}
			return value, nil
		}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					inner, ok := rec.(error)
					if !ok {
						inner = errors.New("unexpected failure")
					}
					err = errDocmost("Edit #%d (%s) failed, nothing was written: %v", i+1, edit.Mode, inner)
					failed = true
				}
			}()
			switch edit.Mode {
			case "replace_text":
				oldText, e1 := need(edit.OldText, "old_text")
				mustNoErr(e1)
				newText, e2 := need(edit.NewText, "new_text")
				mustNoErr(e2)
				next, count, err := ReplaceTextInDoc(current, oldText, newText, edit.ReplaceAll)
				if err != nil {
					panic(err)
				}
				current = next
				applied = append(applied, Json{"mode": edit.Mode, "replaced": float64(count)})
			case "replace_section", "insert_after_section", "insert_in_section", "delete_section":
				heading, e := need(edit.Heading, "heading")
				mustNoErr(e)
				switch edit.Mode {
				case "replace_section":
					md, e2 := need(edit.Markdown, "markdown")
					mustNoErr(e2)
					current = ReplaceSection(current, heading, md)
				case "insert_after_section":
					md, e2 := need(edit.Markdown, "markdown")
					mustNoErr(e2)
					current = InsertAfterSection(current, heading, md)
				case "insert_in_section":
					md, e2 := need(edit.Markdown, "markdown")
					mustNoErr(e2)
					at := edit.At
					if at == "" {
						at = "end"
					}
					current = InsertInSection(current, heading, md, at)
				default:
					current = DeleteSection(current, heading)
				}
				applied = append(applied, Json{"mode": edit.Mode, "heading": heading})
			default:
				panic(errDocmost("Unknown edit mode: %s", edit.Mode))
			}
		}()
	}
	if err != nil {
		return nil, nil, err
	}
	return current, applied, nil
}

// ExportFileName derives a safe filename from a Content-Disposition header.
var reFilename = regexp.MustCompile(`(?i)filename\*?=(?:UTF-8'')?"?([^";]+)"?`)

func ExportFileName(contentDisposition, contentType string, bytes []byte, fallbackBase string) string {
	match := reFilename.FindStringSubmatch(contentDisposition)
	if len(match) > 1 && match[1] != "" {
		name := match[1]
		// JS decodeURIComponent; malformed percent encoding keeps the raw value.
		if decoded, err := url.PathUnescape(name); err == nil {
			name = decoded
		}
		// The header is remote-controlled: never let it escape the export directory.
		name = sanitizeExportName(name)
		if name == "" {
			return "export"
		}
		return name
	}
	return fallbackBase + ExportExtension(contentType, bytes)
}

func sanitizeExportName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if r == '<' || r == '>' || r == ':' || r == '"' || r == '|' || r == '?' || r == '*' || (r >= 0x00 && r <= 0x1f) {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.TrimLeft(b.String(), ".")
}

// ExportExtension picks an extension by magic bytes or content type.
func ExportExtension(contentType string, bytes []byte) string {
	if IsZip(bytes) {
		return ".zip"
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") {
		return ".html"
	}
	if strings.Contains(ct, "zip") {
		return ".zip"
	}
	return ".md"
}

// IsZip checks the PK zip magic.
func IsZip(bytes []byte) bool {
	return len(bytes) >= 4 &&
		bytes[0] == 0x50 && bytes[1] == 0x4b &&
		(bytes[2] == 0x03 || bytes[2] == 0x05 || bytes[2] == 0x07)
}

// Fractional position keys (Docmost orders siblings by these strings).
const indexAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func padKey(key string) string {
	for len(key) < 5 {
		key += "0"
	}
	if len(key) > 12 {
		key = key[:12]
	}
	return key
}

func alphabetIndexOf(r byte) int {
	for i := 0; i < len(indexAlphabet); i++ {
		if indexAlphabet[i] == r {
			return i
		}
	}
	return -1
}

func alphabetAt(i int) byte {
	if i < 0 {
		i = 0
	}
	if i >= len(indexAlphabet) {
		i = len(indexAlphabet) - 1
	}
	return indexAlphabet[i]
}

// GeneratePosition returns a position key between before and after.
func GeneratePosition(before, after string) string {
	if before == "" && after == "" {
		return "a0000"
	}
	if before == "" && after != "" {
		first := byte('z')
		rest := ""
		if len(after) > 0 {
			first = after[0]
			if len(after) > 1 {
				rest = after[1:]
			}
		}
		return padKey(midpointStr(string(alphabetAt(0)), string(first)) + rest)
	}
	if before != "" && after == "" {
		return padKey(incrementKey(before))
	}
	return padKey(midpointStr(before, after))
}

func incrementKey(key string) string {
	chars := []byte(key)
	for i := len(chars) - 1; i >= 0; i-- {
		idx := alphabetIndexOf(chars[i])
		if idx < 0 {
			idx = 0
		}
		if idx < len(indexAlphabet)-1 {
			chars[i] = alphabetAt(idx + 1)
			return string(chars)
		}
		chars[i] = alphabetAt(0)
	}
	return key + "0"
}

func midpointStr(a, b string) string {
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	if maxLen < 5 {
		maxLen = 5
	}
	left := a
	for len(left) < maxLen {
		left += string(alphabetAt(0))
	}
	right := b
	for len(right) < maxLen {
		right += string(alphabetAt(len(indexAlphabet) - 1))
	}
	var result []byte
	for i := 0; i < maxLen; i++ {
		ai := alphabetIndexOf(left[i])
		bi := alphabetIndexOf(right[i])
		if ai < 0 {
			ai = 0
		}
		if bi < 0 {
			bi = 0
		}
		result = append(result, alphabetAt((ai+bi)/2))
	}
	s := string(result)
	if s == a || s == b {
		return a + "V"
	}
	return s
}
