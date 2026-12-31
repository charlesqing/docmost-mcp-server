package transport

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charlesqing/docmost-mcp-server/internal/config"
	"github.com/charlesqing/docmost-mcp-server/internal/core"
)

// TestMetricsEndpointOnByDefault checks that /metrics serves the Prometheus
// exposition when not disabled, behind the same Host allowlist as /healthz.
func TestMetricsEndpointOnByDefault(t *testing.T) {
	httpCfg := guardCfg("")
	mcpHandler := http.NotFoundHandler()
	gate := newSessionGate(httpCfg)
	srv := httptest.NewServer(newHTTPMux(httpCfg, mcpHandler, gate, core.NewPool(config.Config{})))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /metrics status = %d, want 200", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type = %q, want Prometheus text", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	// Prime the store then re-render: empty scrape is valid, but after any
	// observation the docmost_mcp series must appear.
	if !strings.Contains(string(body), "docmost_mcp") {
		// Trigger an observation via the middleware on the mux itself.
		res, _ := http.Get(srv.URL + "/healthz")
		res.Body.Close()
		res2, err2 := http.Get(srv.URL + "/metrics")
		if err2 != nil {
			t.Fatalf("GET /metrics after traffic: %v", err2)
		}
		defer res2.Body.Close()
		b2, _ := io.ReadAll(res2.Body)
		if !strings.Contains(string(b2), "docmost_mcp_http_requests_total") {
			t.Errorf("metrics render missing docmost_mcp series after traffic:\n%s", b2)
		}
	}
}

// TestMetricsEndpointExposesAvgGauges mirrors openobserve-mcp-server's metric
// naming: every duration summary must also surface a *_avg gauge so a single
// scrape can read the mean without dividing sum/count in the monitoring system.
func TestMetricsEndpointExposesAvgGauges(t *testing.T) {
	httpCfg := guardCfg("")
	srv := httptest.NewServer(newHTTPMux(httpCfg, http.NotFoundHandler(), newSessionGate(httpCfg), core.NewPool(config.Config{})))
	t.Cleanup(srv.Close)

	// Drive real traffic through the mux so an HTTP observation exists.
	res, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	res.Body.Close()

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "# TYPE docmost_mcp_http_duration_seconds_avg gauge\n") {
		t.Errorf("missing http avg gauge TYPE:\n%s", body)
	}
	if !strings.Contains(string(body), `docmost_mcp_http_duration_seconds_avg{path="/healthz"}`) {
		t.Errorf("missing http avg gauge sample:\n%s", body)
	}
}

// TestMetricsEndpointCanBeDisabled checks DOCMOST_HTTP_METRICS_OFF=true.
func TestMetricsEndpointCanBeDisabled(t *testing.T) {
	httpCfg := guardCfg("")
	httpCfg.MetricsOff = true
	srv := httptest.NewServer(newHTTPMux(httpCfg, http.NotFoundHandler(), newSessionGate(httpCfg), core.NewPool(config.Config{})))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("GET /metrics with METRICS_OFF status = %d, want 404", resp.StatusCode)
	}
}

// TestMetricsHonoursHostAllowlist checks the 403 path mirrors /healthz.
func TestMetricsHonoursHostAllowlist(t *testing.T) {
	httpCfg := guardCfg("", "allowed.example.com")
	srv := httptest.NewServer(newHTTPMux(httpCfg, http.NotFoundHandler(), newSessionGate(httpCfg), core.NewPool(config.Config{})))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/metrics", nil)
	req.Host = "evil.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("disallowed host status = %d, want 403", resp.StatusCode)
	}
}

// TestUnknownRoutesCollapseToOther ensures scanner noise cannot grow metrics.
func TestUnknownRoutesCollapseToOther(t *testing.T) {
	httpCfg := config.DefaultHTTPConfig
	srv := httptest.NewServer(newHTTPMux(httpCfg, http.NotFoundHandler(), newSessionGate(httpCfg), core.NewPool(config.Config{})))
	t.Cleanup(srv.Close)

	for i := 0; i < 3; i++ {
		r, _ := http.Get(srv.URL + "/scan-noise-" + string(rune('a'+i)))
		r.Body.Close()
	}
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "/scan-noise") {
		t.Errorf("unknown path leaked into metrics labels:\n%s", body)
	}
	if !strings.Contains(string(body), `path="/other"`) {
		t.Errorf("missing /other collapsed label:\n%s", body)
	}
}
