package core

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestParseBodyRejectsOversizedContentLength exercises the cheap pre-check:
// a ContentLength above the cap fails before a single body byte is read.
func TestParseBodyRejectsOversizedContentLength(t *testing.T) {
	resp := &http.Response{
		StatusCode:    200,
		ContentLength: maxResponseBytes + 1,
		Body:          io.NopCloser(strings.NewReader("should not be read")),
	}
	if _, err := parseBody(resp); err == nil {
		t.Fatal("expected error for oversized ContentLength, got nil")
	} else if !strings.Contains(err.Error(), "cap") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestParseBodyRejectsOversizedBody exercises the LimitReader path: an
// unknown-length body larger than the cap is truncated and must error, not
// silently parse the first 32 MiB.
func TestParseBodyRejectsOversizedBody(t *testing.T) {
	huge := bytes.NewBuffer(make([]byte, 0, maxResponseBytes+16))
	huge.WriteString(strings.Repeat("a", maxResponseBytes+16))
	resp := &http.Response{
		StatusCode:    200,
		ContentLength: -1,
		Body:          io.NopCloser(huge),
	}
	if _, err := parseBody(resp); err == nil {
		t.Fatal("expected error for oversized streamed body, got nil")
	}
}

// TestParseBodyStillParsesNormalPayloads guards against the cap breaking
// regular traffic.
func TestParseBodyStillParsesNormalPayloads(t *testing.T) {
	resp := &http.Response{
		StatusCode:    200,
		ContentLength: -1,
		Body:          io.NopCloser(strings.NewReader(`{"ok":true}`)),
	}
	payload, err := parseBody(resp)
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	m, ok := payload.(map[string]any)
	if !ok || m["ok"] != true {
		t.Fatalf("unexpected payload: %#v", payload)
	}
}
