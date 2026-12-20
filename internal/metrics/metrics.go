// Package metrics implements a tiny, dependency-free Prometheus text-format
// metrics store. It deliberately avoids github.com/prometheus/client_golang
// to keep the binary a single static executable. Exposed series (all
// monotonic):
//
//	docmost_mcp_tool_calls_total{tool,status}             counter
//	docmost_mcp_tool_duration_seconds{tool}               summary (sum/count)
//	docmost_mcp_tool_duration_seconds_avg{tool}           gauge (seconds)
//	docmost_mcp_http_requests_total{path,status}          counter
//	docmost_mcp_http_duration_seconds{path}               summary (sum/count)
//	docmost_mcp_http_duration_seconds_avg{path}           gauge (seconds)
//
// The *_avg gauges are derived from sum/count at render time (no extra state)
// and mirror the naming of openobserve-mcp-server so a Zabbix item can read a
// single sample instead of doing the division itself.
package metrics

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Default is the process-wide store used by both the tool layer and the HTTP
// server. stdio mode records into it too; the series are simply never
// rendered anywhere, which costs nothing measurable.
var Default = NewStore()

// Store is a thread-safe counter/duration accumulator.
type Store struct {
	mu       sync.Mutex
	counters map[string]float64 // label-joined key -> count
	seconds  map[string]float64 // label-joined key -> total seconds
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		counters: map[string]float64{},
		seconds:  map[string]float64{},
	}
}

func key(name string, labels map[string]string) string {
	if len(labels) == 0 {
		return name
	}
	parts := make([]string, 0, len(labels))
	for k, v := range labels {
		parts = append(parts, k+"=\""+escape(v)+"\"")
	}
	sort.Strings(parts)
	return name + "{" + strings.Join(parts, ",") + "}"
}

// escape applies Prometheus label-value escaping.
func escape(v string) string {
	r := strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
	return r.Replace(v)
}

// IncCounter increments a counter by one.
func (s *Store) IncCounter(name string, labels map[string]string) {
	s.mu.Lock()
	s.counters[key(name, labels)]++
	s.mu.Unlock()
}

// ObserveDuration adds d to a duration summary (sum + count share labels).
func (s *Store) ObserveDuration(name string, labels map[string]string, d time.Duration) {
	k := key(name, labels)
	s.mu.Lock()
	s.seconds[k] += d.Seconds()
	s.counters[k+"_count"]++
	s.mu.Unlock()
}

// ObserveHTTPRequest records one HTTP request against a normalized path.
func (s *Store) ObserveHTTPRequest(path string, status int, d time.Duration) {
	labels := map[string]string{"path": path, "status": strconv.Itoa(status)}
	s.IncCounter("docmost_mcp_http_requests_total", labels)
	s.ObserveDuration("docmost_mcp_http_duration_seconds", map[string]string{"path": path}, d)
}

// Middleware wraps an http.Handler with request metrics. route is the
// normalized path template used as the label (e.g. "/mcp", "/healthz").
func (s *Store) Middleware(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.ObserveHTTPRequest(route, rec.status, time.Since(start))
	})
}

// RouteMiddleware wraps an http.Handler with request metrics, labelling each
// request with routeOf(r). Callers should normalize unknown paths to "/other"
// so scanner noise cannot grow the label maps without limit.
func (s *Store) RouteMiddleware(routeOf func(*http.Request) string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.ObserveHTTPRequest(routeOf(r), rec.status, time.Since(start))
	})
}

// statusRecorder captures the response status for metrics. For SSE streams
// the recorded status is the one written by the first WriteHeader, which is
// exactly what Prometheus should see.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the underlying ResponseWriter so
// deadlines on streamable responses keep working under the recorder.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// Flush passes through so SSE streaming keeps working under the recorder.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Render produces the Prometheus text exposition (content-type
// "text/plain; version=0.0.4"). Output is sorted for stable scrapes.
func (s *Store) Render() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Collect sorted counter keys.
	cKeys := make([]string, 0, len(s.counters))
	for k := range s.counters {
		cKeys = append(cKeys, k)
	}
	sort.Strings(cKeys)

	var b strings.Builder
	declared := map[string]bool{}
	declare := func(base, typ, help string) {
		if !declared[base] {
			fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", base, help, base, typ)
			declared[base] = true
		}
	}

	// Counters, excluding summary _count keys (rendered with their family).
	for _, k := range cKeys {
		if strings.HasSuffix(k, "_count") && strings.Contains(k, "_duration_seconds") {
			continue
		}
		base, labels := splitKey(k)
		declare(base, "counter", "Monotonic counter.")
		fmt.Fprintf(&b, "%s%s %.0f\n", base, labels, s.counters[k])
	}

	// Duration summaries, plus the derived *_avg gauge. The gauge is the
	// ratio of sum/count at scrape time: no extra mutable state, and it can
	// never drift from the summary it is derived from. Naming and HELP text
	// match openobserve-mcp-server's metrics exposition.
	for _, k := range cKeys {
		if !strings.HasSuffix(k, "_count") || !strings.Contains(k, "_duration_seconds") {
			continue
		}
		stem := strings.TrimSuffix(k, "_count") // "name{labels}"
		base, labels := splitKey(stem)
		sum, count := s.seconds[stem], s.counters[k]
		declare(base, "summary", "Duration observations (sum/count).")
		fmt.Fprintf(&b, "%s_sum%s %s\n", base, labels, formatSeconds(sum))
		fmt.Fprintf(&b, "%s_count%s %.0f\n", base, labels, count)
		if count > 0 {
			declare(base+"_avg", "gauge", "Average duration in seconds.")
			fmt.Fprintf(&b, "%s_avg%s %s\n", base, labels, formatSeconds(sum/count))
		}
	}
	return b.String()
}

// splitKey separates "name{labels}" into name and "{labels}".
func splitKey(k string) (string, string) {
	if i := strings.IndexByte(k, '{'); i >= 0 {
		return k[:i], k[i:]
	}
	return k, ""
}

func formatSeconds(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// ContentType is the Prometheus text exposition content type.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"
