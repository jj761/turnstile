package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
)

func TestProxyHeaderHygieneAndModes(t *testing.T) {
	var seenCookie string
	var seenTurnstileHdr string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookie = r.Header.Get("Cookie")
		seenTurnstileHdr = r.Header.Get("X-Turnstile-Spoof")
		w.Header().Set("X-Turnstile-Leak", "secret")
		_, _ = w.Write([]byte("upstream ok"))
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Upstream = upstream.URL
	cfg.UpstreamURL, _ = url.Parse(upstream.URL)
	cfg.Mode = "limiter"
	cfg.Gate.Algorithm = "fixed"
	cfg.Gate.Fixed.Limit = 1
	cfg.Gate.QueueTimeout = 50 * time.Millisecond

	_ = cfg.Validate()
	m := metrics.New()
	clk := clock.Real()
	g := gate.New(gate.NewLimiter(clk, cfg.Gate), clk, cfg.Gate.QueueTimeout, m)
	h, err := New(cfg, g, gate.NewRTTHistogram(clk), m, clk)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	ts := httptest.NewServer(h)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/results", nil)
	req.Header.Set("Cookie", "ts_pass=abc; NITSESSION=sess123; ts_did=dev1")
	req.Header.Set("X-Turnstile-Spoof", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /results: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if seenCookie != "NITSESSION=sess123" {
		t.Fatalf("upstream saw Cookie %q, want NITSESSION=sess123", seenCookie)
	}
	if seenTurnstileHdr != "" {
		t.Fatalf("upstream saw spoofed header %q", seenTurnstileHdr)
	}
	if resp.Header.Get("X-Turnstile-Leak") != "" {
		t.Fatalf("client saw leaked X-Turnstile header")
	}

	// Healthz responds 200 without upstream.
	respH, err := http.Get(ts.URL + "/__turnstile/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = respH.Body.Close()
	if respH.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", respH.StatusCode)
	}
}

func TestProxySheddingBusyPageAndJSON(t *testing.T) {
	block := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Upstream = upstream.URL
	cfg.Mode = "limiter"
	cfg.Gate.Algorithm = "fixed"
	cfg.Gate.Fixed.Limit = 1
	cfg.Gate.QueueTimeout = 25 * time.Millisecond
	_ = cfg.Validate()

	clk := clock.Real()
	g := gate.New(gate.NewLimiter(clk, cfg.Gate), clk, cfg.Gate.QueueTimeout, nil)
	h, err := New(cfg, g, nil, nil, clk)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Saturate the single gate slot.
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		resp, err := http.Get(ts.URL + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	for g.Snapshot().Inflight < 1 {
		time.Sleep(time.Millisecond)
	}

	// HTML client gets 503 busy page.
	reqHTML, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	reqHTML.Header.Set("Accept", "text/html")
	respHTML, err := http.DefaultClient.Do(reqHTML)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	bufBytes := make([]byte, 1024)
	n, _ := respHTML.Body.Read(bufBytes)
	buf.Write(bufBytes[:n])
	_ = respHTML.Body.Close()
	if respHTML.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for HTML shed, got %d", respHTML.StatusCode)
	}
	if !strings.Contains(buf.String(), `data-turnstile="busy"`) {
		t.Fatalf("expected busy marker in %q", buf.String())
	}

	// JSON client gets 503 JSON + Retry-After.
	reqJSON, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	reqJSON.Header.Set("Accept", "application/json")
	respJSON, err := http.DefaultClient.Do(reqJSON)
	if err != nil {
		t.Fatal(err)
	}
	_ = respJSON.Body.Close()
	if respJSON.StatusCode != http.StatusServiceUnavailable || respJSON.Header.Get("Retry-After") != "2" {
		t.Fatalf("unexpected JSON shed response: %d Retry-After=%q", respJSON.StatusCode, respJSON.Header.Get("Retry-After"))
	}
	close(block)
	<-bgDone
}
