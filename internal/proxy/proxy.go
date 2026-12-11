// Package proxy implements the Turnstile reverse proxy, RTT measurement, header hygiene, and overload shedding.
package proxy

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
)

//go:embed busy.html
var busyFS embed.FS

type rttContextKey struct{}

type rttOutcome struct {
	mu      sync.Mutex
	rtt     time.Duration
	dropped bool
}

func (o *rttOutcome) set(rtt time.Duration, dropped bool) {
	o.mu.Lock()
	o.rtt = rtt
	o.dropped = dropped
	o.mu.Unlock()
}

func (o *rttOutcome) get() (time.Duration, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rtt, o.dropped
}

type rttTransport struct {
	base    http.RoundTripper
	clk     clock.Clock
	dropRTT time.Duration
	hist    *gate.RTTHistogram
	metrics *metrics.Metrics
}

func (t *rttTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := t.clk.Now()
	resp, err := t.base.RoundTrip(req)
	rtt := t.clk.Since(start)

	dropped := err != nil || rtt > t.dropRTT
	if resp != nil && (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout) {
		dropped = true
	}

	if t.hist != nil {
		t.hist.Observe(rtt)
	}
	if t.metrics != nil {
		t.metrics.UpstreamRTT.Observe(rtt.Seconds())
	}
	if out, ok := req.Context().Value(rttContextKey{}).(*rttOutcome); ok && out != nil {
		out.set(rtt, dropped)
	}
	return resp, err
}

// Handler is the main Turnstile HTTP entrypoint handling healthz, gate, and reverse proxying.
type Handler struct {
	cfg      config.Config
	gate     *gate.Gate
	hist     *gate.RTTHistogram
	metrics  *metrics.Metrics
	rp       *httputil.ReverseProxy
	busyTmpl *template.Template
	busyBody []byte

	modeMu sync.RWMutex
	mode   string

	statsMu sync.Mutex
	reqs    int64
	sheds   int64
	drops   int64

	totalActive atomic.Int64
}

// New constructs a proxy Handler for cfg, g, hist, and m.
func New(cfg config.Config, g *gate.Gate, hist *gate.RTTHistogram, m *metrics.Metrics, clk clock.Clock) (*Handler, error) {
	if clk == nil {
		clk = clock.Real()
	}
	tmpl, err := template.ParseFS(busyFS, "busy.html")
	if err != nil {
		return nil, err
	}
	var busyBuf bytes.Buffer
	_ = tmpl.ExecuteTemplate(&busyBuf, "busy.html", map[string]any{
		"Title":      cfg.Room.Branding.Title,
		"RetryAfter": 2,
	})

	baseTransport := &http.Transport{
		MaxIdleConns:        2000,
		MaxIdleConnsPerHost: 2000,
		MaxConnsPerHost:     2000,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}

	h := &Handler{
		cfg:      cfg,
		gate:     g,
		hist:     hist,
		metrics:  m,
		busyTmpl: tmpl,
		busyBody: busyBuf.Bytes(),
		mode:     cfg.Mode,
	}

	rp := &httputil.ReverseProxy{
		Transport: &rttTransport{
			base:    baseTransport,
			clk:     clk,
			dropRTT: cfg.Gate.DropRTT,
			hist:    hist,
			metrics: m,
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(cfg.UpstreamURL)
			pr.SetXForwarded()
			cleanRequestHeaders(pr.Out, cfg.Cookies.Prefix)
		},
		ModifyResponse: func(resp *http.Response) error {
			cleanTurnstileHeaders(resp.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			if prefersJSON(r) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"upstream_unavailable"}`))
				return
			}
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}
	h.rp = rp
	return h, nil
}

// Mode returns the active operating mode.
func (h *Handler) Mode() string {
	h.modeMu.RLock()
	defer h.modeMu.RUnlock()
	return h.mode
}

// SetMode changes the operating mode at runtime.
func (h *Handler) SetMode(mode string) error {
	switch mode {
	case "off", "limiter", "auto", "always":
		h.modeMu.Lock()
		h.mode = mode
		h.modeMu.Unlock()
		return nil
	default:
		return errors.New("invalid mode")
	}
}

// ServeHTTP routes Turnstile health endpoints, gate admission, and upstream proxying.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__turnstile/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}

	mode := h.Mode()
	if mode == "off" {
		h.incMetric("proxied")
		h.rp.ServeHTTP(w, r)
		return
	}

	outcomeLabel := "proxied"
	if h.isBypassed(r.URL.Path) {
		outcomeLabel = "bypass"
	}

	h.proxyThroughGate(w, r, outcomeLabel)
}

func (h *Handler) proxyThroughGate(w http.ResponseWriter, r *http.Request, outcomeLabel string) {
	h.recordReq()
	release, err := h.gate.Acquire(r.Context())
	if err != nil {
		if errors.Is(err, gate.ErrShed) {
			h.recordShed()
			h.incMetric("shed")
			h.writeBusy(w, r)
			return
		}
		return
	}

	out := &rttOutcome{}
	ctx := context.WithValue(r.Context(), rttContextKey{}, out)
	req := r.WithContext(ctx)

	h.totalActive.Add(1)
	defer func() {
		h.totalActive.Add(-1)
		rtt, dropped := out.get()
		if dropped {
			h.recordDrop()
		}
		release(rtt, dropped)
	}()

	h.incMetric(outcomeLabel)
	h.rp.ServeHTTP(w, req)
}

func (h *Handler) isBypassed(path string) bool {
	for _, re := range h.cfg.BypassRegexes {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

func (h *Handler) writeBusy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "2")
	w.Header().Set("Cache-Control", "no-store")
	if prefersJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":       "busy",
			"retry_after": 2,
		})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write(h.busyBody)
}

func (h *Handler) incMetric(outcome string) {
	if h.metrics != nil {
		h.metrics.RequestsTotal.WithLabelValues(outcome).Inc()
	}
}

func (h *Handler) recordReq() {
	h.statsMu.Lock()
	h.reqs++
	h.statsMu.Unlock()
}

func (h *Handler) recordShed() {
	h.statsMu.Lock()
	h.sheds++
	h.statsMu.Unlock()
}

func (h *Handler) recordDrop() {
	h.statsMu.Lock()
	h.drops++
	h.statsMu.Unlock()
}

// cleanRequestHeaders strips X-Turnstile-* headers and <prefix>* cookies before forwarding upstream.
func cleanRequestHeaders(req *http.Request, cookiePrefix string) {
	cleanTurnstileHeaders(req.Header)
	rawCookies := req.Header.Values("Cookie")
	if len(rawCookies) == 0 {
		return
	}
	var kept []string
	for _, header := range rawCookies {
		for _, part := range strings.Split(header, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name, _, _ := strings.Cut(part, "=")
			if strings.HasPrefix(strings.TrimSpace(name), cookiePrefix) {
				continue
			}
			kept = append(kept, part)
		}
	}
	req.Header.Del("Cookie")
	if len(kept) > 0 {
		req.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

func cleanTurnstileHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-turnstile-") {
			h.Del(k)
		}
	}
}

func prefersJSON(r *http.Request) bool {
	acc := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(acc, "application/json") && !strings.Contains(acc, "text/html")
}
