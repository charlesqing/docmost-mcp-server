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
