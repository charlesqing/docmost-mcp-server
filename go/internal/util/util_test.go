package util

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// Fixtures ported from src/util.test.ts so the Go renderer stays
// byte-compatible with the TS suite.

func mdToPM(t *testing.T, md string) Json {
	t.Helper()
	return MarkdownToProseMirror(md)
}

func pmToMD(t *testing.T, doc Json) string {
	t.Helper()
	return ProseMirrorToMarkdown(doc)
}

const pageMD = "intro\n\n# A\n\na1\n\n## B\n\nb1\n\n### C\n\nc1\n\n## B2\n\nlast\n\n## Notes\n\nn1\n\n## Notes\n\nn2"

func pageDoc(t *testing.T) Json { return mdToPM(t, pageMD) }

func TestUnwrapPrefersDataEnvelopes(t *testing.T) {
	got := Unwrap(map[string]any{"data": map[string]any{"id": "1"}, "success": true, "status": float64(200)})
	if m, ok := got.(map[string]any); !ok || m["id"] != "1" {
		t.Fatalf("unwrap with envelope: %#v", got)
	}
	got = Unwrap(map[string]any{"id": "1"})
	if m, ok := got.(map[string]any); !ok || m["id"] != "1" {
		t.Fatalf("unwrap plain: %#v", got)
	}
}

func TestAsItemsShapes(t *testing.T) {
	cases := []any{
		[]any{map[string]any{"id": float64(1)}},
		map[string]any{"items": []any{map[string]any{"id": float64(1)}}, "meta": map[string]any{"hasNextPage": false}},
		map[string]any{"data": map[string]any{"items": []any{map[string]any{"id": float64(1)}}}},
	}
	for i, c := range cases {
		if len(AsItems(c).Items) != 1 {
			t.Fatalf("case %d: expected 1 item", i)
		}
	}
}

func TestCompareSemver(t *testing.T) {
	if CompareSemver("0.71.0", "0.70.0") <= 0 {
		t.Fatal("0.71.0 should be greater")
	}
	if CompareSemver("0.25.3", "0.71.0") >= 0 {
		t.Fatal("0.25.3 should be less")
	}
	if CompareSemver("0.95.0", "0.95.0") != 0 {
		t.Fatal("equal versions")
	}
}

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{map[string]any{"version": "0.95.0"}, "0.95.0"},
		{map[string]any{"data": map[string]any{"releaseVersion": "v0.71.1"}, "success": true}, "0.71.1"},
		{map[string]any{"currentVersion": "0.95.0", "latestVersion": "0.96.0"}, "0.95.0"},
		{map[string]any{"data": map[string]any{"currentVersion": "v0.88.0"}, "success": true}, "0.88.0"},
		{"v0.71.0", "0.71.0"},
	}
	for _, c := range cases {
		if got := ParseVersion(c.in); got != c.want {
			t.Fatalf("ParseVersion(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMarkdownRoundTripSimple(t *testing.T) {
	doc := mdToPM(t, "Hello\n\nWorld")
	if doc["type"] != "doc" {
		t.Fatal("type should be doc")
	}
	if pmToMD(t, doc) != "Hello\n\nWorld" {
		t.Fatalf("round trip: %q", pmToMD(t, doc))
	}
}

func TestMarkdownKeepsListsAndCode(t *testing.T) {
	source := "Intro\n\n- one\n- two\n\n```js\nconst x = 1\n```"
	doc := mdToPM(t, source)
	blocks, _ := doc["content"].([]any)
	var types []string
	for _, b := range blocks {
		types = append(types, b.(Json)["type"].(string))
	}
	want := "paragraph,bulletList,codeBlock"
	if strings.Join(types, ",") != want {
		t.Fatalf("types = %v, want %s", types, want)
	}
	back := pmToMD(t, doc)
	for _, re := range []string{`(?m)^- one$`, `(?m)^- two$`, "```js", "const x = 1"} {
		if !regexp.MustCompile(re).MatchString(back) {
			t.Fatalf("back missing %q: %q", re, back)
		}
	}
}

func TestRenderListAndCode(t *testing.T) {
	doc := Json{"type": "doc", "content": []any{
		Json{"type": "bulletList", "content": []any{
			Json{"type": "listItem", "content": []any{
				Json{"type": "paragraph", "content": []any{Json{"type": "text", "text": "alpha"}}},
			}},
		}},
		Json{"type": "codeBlock", "attrs": Json{"language": "ts"}, "content": []any{Json{"type": "text", "text": "type X = 1"}}},
	}}
	want := "- alpha\n\n```ts\ntype X = 1\n```"
	if got := pmToMD(t, doc); got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
}

func TestExportFileNameStripsTraversal(t *testing.T) {
	bytes := []byte{35, 32}
	if got := ExportFileName(`attachment; filename="../../etc/passwd"`, "text/markdown", bytes, "page"); got != "passwd" {
		t.Fatalf("traversal = %q", got)
	}
	if got := ExportFileName("attachment; filename=%2e%2e%2fsecret%2e%6d%64", "text/markdown", bytes, "page"); got != "secret.md" {
		t.Fatalf("percent = %q", got)
	}
}

func TestMarkdownLinksRejectSchemes(t *testing.T) {
	doc := mdToPM(t, "[x](javascript:alert(1)) and [ok](https://example.com)")
	j, _ := json.Marshal(doc)
	if strings.Contains(string(j), "javascript:") {
		t.Fatalf("javascript scheme leaked: %s", j)
	}
	if !strings.Contains(string(j), "https://example.com") {
		t.Fatalf("https link lost: %s", j)
	}
}

func TestExportFileNameFallbacks(t *testing.T) {
	if got := ExportFileName(`attachment; filename="Smoke parent.md"`, "text/markdown", []byte{35, 32}, "page"); got != "Smoke parent.md" {
		t.Fatalf("quoted name = %q", got)
	}
	if got := ExportFileName("", "application/zip", []byte{0x50, 0x4b, 0x03, 0x04}, "space-1"); got != "space-1.zip" {
		t.Fatalf("zip magic = %q", got)
	}
	if got := ExportFileName("", "text/markdown; charset=utf-8", []byte{35, 32, 72}, "page-1"); got != "page-1.md" {
		t.Fatalf("md default = %q", got)
	}
}

func TestOutlineOffsets(t *testing.T) {
	doc := pageDoc(t)
	md := pmToMD(t, doc)
	found := Outline(doc)
	var levels []string
	for _, h := range found {
		levels = append(levels, string(rune('0'+h.Level))+":"+h.Text)
	}
	want := "1:A,2:B,3:C,2:B2,2:Notes,2:Notes"
	if strings.Join(levels, ",") != want {
		t.Fatalf("outline = %v, want %s", levels, want)
	}
	for _, h := range found {
		prefix := strings.Repeat("#", h.Level) + " " + h.Text
		if h.Offset < 0 || h.Offset > len(md) || !strings.HasPrefix(md[h.Offset:], prefix) {
			t.Fatalf("offset %d does not point at %q (md len %d)", h.Offset, prefix, len(md))
		}
	}
}

func TestFindSectionBounds(t *testing.T) {
	doc := pageDoc(t)
	cases := []struct{ heading, want string }{
		{"B", "## B\n\nb1\n\n### C\n\nc1"},
		{"### C", "### C\n\nc1"},
		{"b2", "## B2\n\nlast"},
	}
	for _, c := range cases {
		r, err := FindSection(doc, c.heading)
		if err != nil {
			t.Fatalf("FindSection(%q): %v", c.heading, err)
		}
		if got := SectionToMarkdown(doc, r); got != c.want {
			t.Fatalf("section %q = %q, want %q", c.heading, got, c.want)
		}
	}
	last := mdToPM(t, "# A\n\na\n\n## Last\n\nz")
	r, err := FindSection(last, "Last")
	if err != nil {
		t.Fatal(err)
	}
	if got := SectionToMarkdown(last, r); got != "## Last\n\nz" {
		t.Fatalf("last section = %q", got)
	}
}

func TestFindSectionRefusals(t *testing.T) {
	doc := pageDoc(t)
	if _, err := FindSection(doc, "Nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing heading err = %v", err)
	}
	if _, err := FindSection(doc, "### B"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("mis-levelled err = %v", err)
	}
	if _, err := FindSection(doc, "Notes"); err == nil || !strings.Contains(err.Error(), "matches 2 sections") {
		t.Fatalf("duplicate err = %v", err)
	}
}

func tNode(text string, marks ...any) Json {
	n := Json{"type": "text", "text": text}
	if len(marks) > 0 {
		n["marks"] = marks
	}
	return n
}

func para(content ...any) Json {
	return Json{"type": "paragraph", "attrs": Json{"id": "x"}, "content": content}
}

func editDoc() Json {
	return Json{"type": "doc", "content": []any{
		para(tNode("Intro text.")),
		para(tNode("Alpha "), tNode("bold", Json{"type": "bold"}), tNode(" word.")),
		Json{"type": "callout", "content": []any{para(tNode("Note: keep this."))}},
		para(tNode("Tail "), Json{"type": "hardBreak"}, tNode("end")),
	}}
}

func contentJSON(t *testing.T, doc Json) string {
	t.Helper()
	b, _ := json.Marshal(doc["content"])
	return string(b)
}

func TestReplaceTextSingleRun(t *testing.T) {
	before := editDoc()
	doc, count, err := ReplaceTextInDoc(before, "Intro text.", "Hello.", false)
	if err != nil || count != 1 {
		t.Fatalf("err=%v count=%d", err, count)
	}
	kids, _ := doc["content"].([]any)
	want, _ := json.Marshal(para(tNode("Hello.")))
	if got, _ := json.Marshal(kids[0]); string(got) != string(want) {
		t.Fatalf("run0 = %s, want %s", got, want)
	}
	rest := editDoc()
	restKids, _ := rest["content"].([]any)
	b, _ := json.Marshal(kids[1:])
	c, _ := json.Marshal(restKids[1:])
	if string(b) != string(c) {
		t.Fatalf("other blocks changed:\n got %s\nwant %s", b, c)
	}
}

func TestReplaceTextAcrossRuns(t *testing.T) {
	doc, _, err := ReplaceTextInDoc(editDoc(), "pha bol", "X", false)
	if err != nil {
		t.Fatal(err)
	}
	kids, _ := doc["content"].([]any)
	want, _ := json.Marshal(para(tNode("AlX"), tNode("d", Json{"type": "bold"}), tNode(" word.")))
	if got, _ := json.Marshal(kids[1]); string(got) != string(want) {
		t.Fatalf("across runs = %s, want %s", got, want)
	}
}

func TestReplaceTextNestedAndBreak(t *testing.T) {
	doc, _, err := ReplaceTextInDoc(editDoc(), "keep this", "drop that", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(contentJSON(t, doc), "Note: drop that.") {
		t.Fatal("nested replacement missed")
	}
	if _, _, err := ReplaceTextInDoc(editDoc(), "Tail end", "x", false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("break-span match err = %v", err)
	}
}

func TestReplaceTextAmbiguity(t *testing.T) {
	if _, _, err := ReplaceTextInDoc(editDoc(), "", "x", false); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("empty err = %v", err)
	}
	if _, _, err := ReplaceTextInDoc(editDoc(), "nope", "x", false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing err = %v", err)
	}
	if _, _, err := ReplaceTextInDoc(editDoc(), "t", "T", false); err == nil || !regexp.MustCompile(`matches \d+ places`).MatchString(err.Error()) {
		t.Fatalf("ambiguous err = %v", err)
	}
	_, count, err := ReplaceTextInDoc(editDoc(), "ext", "EXT", true)
	if err != nil || count != 1 {
		t.Fatalf("ext all: err=%v count=%d", err, count)
	}
	doc, count, err := ReplaceTextInDoc(editDoc(), "a", "A", true)
	if err != nil || count != 2 {
		t.Fatalf("a all: err=%v count=%d", err, count)
	}
	if !strings.Contains(contentJSON(t, doc), "AlphA") || !strings.Contains(contentJSON(t, doc), "TAil") {
		t.Fatalf("replace_all output = %s", contentJSON(t, doc))
	}
}

func stamped(t *testing.T) Json {
	doc := mdToPM(t, "intro\n\n# A\n\na1\n\n## B\n\nb1\n\n### C\n\nc1\n\n## D\n\nd1")
	blocks, _ := doc["content"].([]any)
	for i, b := range blocks {
		bb := b.(Json)
		attrs := Json{"id": "keep" + string(rune('0'+i))}
		for k, v := range getMap(bb, "attrs") {
			attrs[k] = v
		}
		bb["attrs"] = attrs
	}
	return doc
}

func TestReplaceSectionKeepsHeading(t *testing.T) {
	before := stamped(t)
	after := ReplaceSection(stamped(t), "## B", "new body\n\n- x\n- y")
	want := "intro\n\n# A\n\na1\n\n## B\n\nnew body\n\n- x\n- y\n\n## D\n\nd1"
	if got := pmToMD(t, after); got != want {
		t.Fatalf("replaceSection = %q, want %q", got, want)
	}
	kept := func(d Json) string {
		blocks, _ := d["content"].([]any)
		idx := []int{0, 1, 2, len(blocks) - 2, len(blocks) - 1}
		var parts []any
		for _, i := range idx {
			parts = append(parts, blocks[i])
		}
		b, _ := json.Marshal(parts)
		return string(b)
	}
	if kept(after) != kept(stamped(t)) {
		t.Fatal("untouched blocks changed")
	}
	b4, _ := json.Marshal(after["content"].([]any)[4])
	if !regexp.MustCompile(`"id":"[a-z]{12}"`).Match(b4) {
		t.Fatalf("fresh id missing: %s", b4)
	}
	empty := ReplaceSection(stamped(t), "## B", "")
	if got := pmToMD(t, empty); got != "intro\n\n# A\n\na1\n\n## B\n\n## D\n\nd1" {
		t.Fatalf("empty replace = %q", got)
	}
	if pmToMD(t, before) != pmToMD(t, stamped(t)) {
		t.Fatal("input mutated")
	}
}

func TestInsertAfterSection(t *testing.T) {
	want := "intro\n\n# A\n\na1\n\n## B\n\nb1\n\n### C\n\nc1\n\nadded\n\n## D\n\nd1"
	if got := pmToMD(t, InsertAfterSection(stamped(t), "B", "added")); got != want {
		t.Fatalf("insertAfter = %q, want %q", got, want)
	}
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("empty insert_after should panic")
			} else if msg := rec.(error).Error(); !strings.Contains(msg, "must not be empty") {
				t.Fatalf("err = %v", msg)
			}
		}()
		InsertAfterSection(stamped(t), "B", "  ")
	}()
}

func TestInsertInSection(t *testing.T) {
	cases := []struct{ name, at, want string }{
		{"end", "end", "intro\n\n# A\n\na1\n\n## B\n\nb1\n\nadded\n\n### C\n\nc1\n\n## D\n\nd1"},
		{"start", "start", "intro\n\n# A\n\na1\n\n## B\n\nadded\n\nb1\n\n### C\n\nc1\n\n## D\n\nd1"},
		{"default", "", "intro\n\n# A\n\na1\n\n## B\n\nb1\n\nadded\n\n### C\n\nc1\n\n## D\n\nd1"},
		{"no-sub", "", "intro\n\n# A\n\na1\n\n## B\n\nb1\n\n### C\n\nc1\n\n## D\n\nd1\n\nadded"},
		{"under-A", "", "intro\n\n# A\n\na1\n\nadded\n\n## B\n\nb1\n\n### C\n\nc1\n\n## D\n\nd1"},
	}
	for _, c := range cases {
		heading := "B"
		if c.name == "no-sub" {
			heading = "D"
		} else if c.name == "under-A" {
			heading = "A"
		}
		got := pmToMD(t, InsertInSection(stamped(t), heading, "added", c.at))
		if got != c.want {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("empty insert_in_section should panic")
			} else if !strings.Contains(rec.(error).Error(), "must not be empty") {
				t.Fatalf("err = %v", rec)
			}
		}()
		InsertInSection(stamped(t), "B", " ", "end")
	}()
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("bad at should panic")
			} else if !strings.Contains(rec.(error).Error(), "at must be") {
				t.Fatalf("err = %v", rec)
			}
		}()
		InsertInSection(stamped(t), "B", "x", "middle")
	}()
}

func TestInsertThenDeleteSubsection(t *testing.T) {
	kept := DeleteSection(InsertInSection(stamped(t), "B", "added", "end"), "### C")
	want := "intro\n\n# A\n\na1\n\n## B\n\nb1\n\nadded\n\n## D\n\nd1"
	if got := pmToMD(t, kept); got != want {
		t.Fatalf("kept = %q, want %q", got, want)
	}
	doc, _, err := ApplyEdits(stamped(t), []PageEdit{{Mode: "insert_in_section", Heading: "B", Markdown: "added", At: "start"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pmToMD(t, doc), "## B\n\nadded\n\nb1") {
		t.Fatalf("applyEdits insert = %s", pmToMD(t, doc))
	}
}

func TestDeleteSection(t *testing.T) {
	if got := pmToMD(t, DeleteSection(stamped(t), "## B")); got != "intro\n\n# A\n\na1\n\n## D\n\nd1" {
		t.Fatalf("delete B = %q", got)
	}
	if got := pmToMD(t, DeleteSection(stamped(t), "D")); got != "intro\n\n# A\n\na1\n\n## B\n\nb1\n\n### C\n\nc1" {
		t.Fatalf("delete D = %q", got)
	}
}

func TestUnsupportedMarkdownRefused(t *testing.T) {
	cases := []struct{ source, name string }{
		{"| a | b |\n|---|---|\n| 1 | 2 |", "table"},
		{"> quoted", "blockquote"},
		{"![alt](http://x/y.png)", "image"},
		{"- a\n  - nested", "nested list"},
		{"- [ ] todo", "task list"},
		{"---", "horizontal rule"},
		{":::info\nhi\n:::", "callout"},
	}
	for _, c := range cases {
		func() {
			defer func() {
				rec := recover()
				if rec == nil {
					t.Fatalf("%s should be refused", c.name)
					return
				}
				if !strings.Contains(rec.(error).Error(), "Unsupported Markdown: "+c.name) {
					t.Fatalf("%s: err = %v", c.name, rec)
				}
			}()
			ReplaceSection(stamped(t), "B", c.source)
		}()
	}
	// Fenced content is exempt from the table check.
	ReplaceSection(stamped(t), "B", "```md\n| not | a table |\n```")
}

func TestTextResultOmitsNull(t *testing.T) {
	got := TextResult(map[string]any{
		"a": float64(1), "b": nil,
		"c": map[string]any{"d": nil, "e": "x"},
		"f": []any{float64(1), nil},
	})
	want := `{"a":1,"c":{"e":"x"},"f":[1,null]}`
	if got != want {
		t.Fatalf("textResult = %s, want %s", got, want)
	}
	if TextResult("already text") != "already text" {
		t.Fatal("plain strings pass through")
	}
}

func TestGeneratePositionShape(t *testing.T) {
	first := GeneratePosition("", "")
	after := GeneratePosition("a0000", "")
	for _, key := range []string{first, after} {
		if len(key) < 5 || len(key) > 12 {
			t.Fatalf("key length %d: %q", len(key), key)
		}
	}
	if first == after {
		t.Fatal("keys must differ")
	}
}
