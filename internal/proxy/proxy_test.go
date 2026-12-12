package proxy

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/queue"
	"turnstile/internal/room"
	"turnstile/internal/token"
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

type fakeState struct {
	mu       sync.RWMutex
	st       queue.State
	degraded bool
}

func (f *fakeState) LocalState() (queue.State, bool, time.Time) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.st, f.degraded, time.Now()
}

func (f *fakeState) RecordActive(string) {}

func TestProxyAutoRoomPassAndDegradedFallback(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = w.Write([]byte("results"))
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Upstream = upstream.URL
	cfg.Mode = "auto"
	cfg.PoW.Enabled = false
	cfg.Keys = []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.
	_ = cfg.Validate()

	fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
	store := queue.NewFakeStore(fc, "auto", time.Time{})
	kr, _ := token.NewKeyRing(cfg.Keys)
	sp := &fakeState{st: queue.State{Mode: "auto", RoomActive: false, RedeemRatio: 1.0}}
	m := metrics.New()
	rm, err := room.New(cfg, store, kr, fc, m, room.WithStateProvider(sp))
	if err != nil {
		t.Fatal(err)
	}
	g := gate.New(gate.NewFixed(10), fc, time.Second, m)
	h, err := New(cfg, g, gate.NewRTTHistogram(fc), m, fc, WithRoom(rm), WithKeys(kr), WithStateProvider(sp))
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. Inactive auto mode: visitor gets auto-pass + upstream response.
	jar, _ := cookiejar.New(nil)
	passClient := &http.Client{Jar: jar}
	resp, err := passClient.Get(ts.URL + "/results")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "results" {
		t.Fatalf("unexpected auto-pass response: %d %q", resp.StatusCode, string(body))
	}

	// 2. Activate waiting room: visitor WITH pass still reaches upstream, visitor WITHOUT pass gets room HTML / 429 JSON.
	sp.mu.Lock()
	sp.st.RoomActive = true
	sp.mu.Unlock()

	fc.Advance(90 * time.Second) // trigger >60s idle sliding refresh
	respPass, err := passClient.Get(ts.URL + "/results")
	if err != nil {
		t.Fatal(err)
	}
	_ = respPass.Body.Close()
	if respPass.StatusCode != http.StatusOK {
		t.Fatalf("pass holder blocked when room active: %d", respPass.StatusCode)
	}

	// Verify Set-Cookie refreshed ts_pass on sliding interval.
	if !strings.Contains(strings.Join(respPass.Header.Values("Set-Cookie"), ";"), "ts_pass=") {
		t.Fatalf("expected refreshed ts_pass Set-Cookie header")
	}

	// New HTML visitor without pass gets waiting room HTML.
	newResp, err := http.Get(ts.URL + "/results")
	if err != nil {
		t.Fatal(err)
	}
	newBody, _ := io.ReadAll(newResp.Body)
	_ = newResp.Body.Close()
	if newResp.StatusCode != http.StatusOK || !strings.Contains(string(newBody), `data-turnstile="room"`) {
		t.Fatalf("expected waiting room HTML, got %d %q", newResp.StatusCode, string(newBody))
	}

	// JSON caller without pass gets 429 + Retry-After.
	reqJSON, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/x", nil)
	reqJSON.Header.Set("Accept", "application/json")
	jResp, err := http.DefaultClient.Do(reqJSON)
	if err != nil {
		t.Fatal(err)
	}
	_ = jResp.Body.Close()
	if jResp.StatusCode != http.StatusTooManyRequests || jResp.Header.Get("Retry-After") != "5" {
		t.Fatalf("expected 429 JSON with Retry-After=5, got %d", jResp.StatusCode)
	}

	// 3. Redis outage while room inactive allows pass holders and falls back to gate.
	sp.mu.Lock()
	sp.st.RoomActive = false
	sp.degraded = true
	sp.mu.Unlock()
	degResp, err := http.Get(ts.URL + "/results")
	if err != nil {
		t.Fatal(err)
	}
	_ = degResp.Body.Close()
	if degResp.StatusCode != http.StatusOK || upstreamHits != 3 {
		t.Fatalf("expected degraded gate fallback to reach upstream (hits=%d, status=%d)", upstreamHits, degResp.StatusCode)
	}
}
