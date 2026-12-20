package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRenderCounterAndSummary(t *testing.T) {
	s := NewStore()
	s.IncCounter("docmost_mcp_tool_calls_total",
		map[string]string{"tool": "get_page", "status": "ok"})
	s.IncCounter("docmost_mcp_tool_calls_total",
		map[string]string{"tool": "get_page", "status": "ok"})
	s.IncCounter("docmost_mcp_tool_calls_total",
		map[string]string{"tool": "get_page", "status": "error"})
	s.ObserveDuration("docmost_mcp_tool_duration_seconds",
		map[string]string{"tool": "get_page"}, 1500*time.Millisecond)

	out := s.Render()
	if !strings.Contains(out, "# TYPE docmost_mcp_tool_calls_total counter\n") {
		t.Errorf("missing counter declaration:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_tool_calls_total{status="error",tool="get_page"} 1`) {
		t.Errorf("missing error counter sample:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_tool_calls_total{status="ok",tool="get_page"} 2`) {
		t.Errorf("missing ok counter sample:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE docmost_mcp_tool_duration_seconds summary\n") {
		t.Errorf("missing summary declaration:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_tool_duration_seconds_sum{tool="get_page"} 1.5`) {
		t.Errorf("missing summary _sum:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_tool_duration_seconds_count{tool="get_page"} 1`) {
		t.Errorf("missing summary _count:\n%s", out)
	}
	// Derived avg gauge: 1.5s / 1 observation = 1.5.
	if !strings.Contains(out, "# HELP docmost_mcp_tool_duration_seconds_avg Average duration in seconds.\n") {
		t.Errorf("missing avg gauge HELP:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE docmost_mcp_tool_duration_seconds_avg gauge\n") {
		t.Errorf("missing avg gauge TYPE:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_tool_duration_seconds_avg{tool="get_page"} 1.5`) {
		t.Errorf("missing derived avg gauge sample:\n%s", out)
	}
}

func TestHTTPDurationAvgMatchesOpenObserveNaming(t *testing.T) {
	s := NewStore()
	s.ObserveHTTPRequest("/mcp", http.StatusOK, 100*time.Millisecond)
	s.ObserveHTTPRequest("/mcp", http.StatusAccepted, 300*time.Millisecond)
	s.ObserveHTTPRequest("/healthz", http.StatusOK, 2*time.Millisecond)

	out := s.Render()
	// /mcp: (0.1 + 0.3) / 2 = 0.2s, regardless of status split.
	if !strings.Contains(out, `docmost_mcp_http_duration_seconds_avg{path="/mcp"} 0.2`) {
		t.Errorf("missing /mcp avg gauge (expected 0.2s):\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_http_duration_seconds_avg{path="/healthz"} 0.002`) {
		t.Errorf("missing /healthz avg gauge (expected 0.002s):\n%s", out)
	}
	if !strings.Contains(out, "# TYPE docmost_mcp_http_duration_seconds_avg gauge\n") {
		t.Errorf("missing http avg gauge TYPE:\n%s", out)
	}
	// avg is path-scoped: status must not leak into its labels.
	if strings.Contains(out, `docmost_mcp_http_duration_seconds_avg{path="/mcp",status=`) {
		t.Errorf("avg gauge must not carry a status label:\n%s", out)
	}
	// Counter still keeps the per-status breakdown.
	if !strings.Contains(out, `docmost_mcp_http_requests_total{path="/mcp",status="202"} 1`) {
		t.Errorf("status breakdown lost from counter:\n%s", out)
	}
}

func TestRenderEmpty(t *testing.T) {
	if out := NewStore().Render(); out != "" {
		t.Errorf("empty store should render nothing, got %q", out)
	}
}

func TestLabelEscaping(t *testing.T) {
	s := NewStore()
	s.IncCounter("docmost_mcp_tool_calls_total",
		map[string]string{"tool": `we"ird\name` + "\n"})
	out := s.Render()
	if !strings.Contains(out, `tool="we\"ird\\name\n"`) {
		t.Errorf("label value not escaped per Prometheus rules:\n%s", out)
	}
}

func TestRouteMiddlewareRecordsStatusAndRoute(t *testing.T) {
	s := NewStore()
	known := map[string]bool{"/mcp": true}
	h := s.RouteMiddleware(func(r *http.Request) string {
		if known[r.URL.Path] {
			return r.URL.Path
		}
		return "/other"
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/nope", nil))

	out := s.Render()
	if !strings.Contains(out, `docmost_mcp_http_requests_total{path="/mcp",status="418"} 1`) {
		t.Errorf("missing /mcp 418 sample:\n%s", out)
	}
	if !strings.Contains(out, `docmost_mcp_http_requests_total{path="/other",status="418"} 1`) {
		t.Errorf("missing /other normalization:\n%s", out)
	}
	if strings.Contains(out, `path="/nope"`) {
		t.Errorf("unknown path leaked as a label:\n%s", out)
	}
}

func TestRouteMiddlewarePassthroughResponse(t *testing.T) {
	s := NewStore()
	h := s.RouteMiddleware(func(*http.Request) string { return "/x" },
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("body"))
		}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rr.Code != 200 || rr.Body.String() != "body" {
		t.Errorf("response altered by middleware: code=%d body=%q", rr.Code, rr.Body.String())
	}
}
