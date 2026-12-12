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
	"turnstile/internal/queue"
	"turnstile/internal/room"
	"turnstile/internal/token"
)

//go:embed busy.html busy.css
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

// StateProvider exposes cached cluster state and active-user HLL recording.
type StateProvider interface {
	LocalState() (st queue.State, degraded bool, lastRefresh time.Time)
	RecordActive(sid string)
}

// Option customizes optional dependencies on proxy.Handler.
type Option func(*Handler)

// WithRoom attaches a waiting-room Handler to the proxy.
func WithRoom(r *room.Handler) Option {
	return func(h *Handler) { h.room = r }
}

// WithKeys attaches a token.KeyRing for verifying and refreshing passes.
func WithKeys(k *token.KeyRing) Option {
	return func(h *Handler) { h.keys = k }
}

// WithStateProvider attaches a controller.Runtime (or stub) to the proxy.
func WithStateProvider(sp StateProvider) Option {
	return func(h *Handler) { h.state = sp }
}

// Handler is the main Turnstile HTTP entrypoint handling healthz, room, pass validation, gate, and reverse proxying.
type Handler struct {
	cfg      config.Config
	clk      clock.Clock
	gate     *gate.Gate
	hist     *gate.RTTHistogram
	metrics  *metrics.Metrics
	room     *room.Handler
	keys     *token.KeyRing
	state    StateProvider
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
func New(cfg config.Config, g *gate.Gate, hist *gate.RTTHistogram, m *metrics.Metrics, clk clock.Clock, opts ...Option) (*Handler, error) {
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
		clk:      clk,
		gate:     g,
		hist:     hist,
		metrics:  m,
		busyTmpl: tmpl,
		busyBody: busyBuf.Bytes(),
		mode:     cfg.Mode,
	}
	for _, opt := range opts {
		opt(h)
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

// SetStateProvider attaches the controller runtime after construction.
func (h *Handler) SetStateProvider(sp StateProvider) {
	h.state = sp
}

// Mode returns the active operating mode (preferring cluster state when healthy).
func (h *Handler) Mode() string {
	if h.state != nil {
		st, degraded, _ := h.state.LocalState()
		if !degraded && st.Mode != "" {
			return st.Mode
		}
	}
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

// DrainNodeStats implements controller.StatsSource by returning per-second request/shed/drop/room deltas.
func (h *Handler) DrainNodeStats() queue.NodeStats {
	h.statsMu.Lock()
	reqs := h.reqs
	sheds := h.sheds
	drops := h.drops
	h.reqs = 0
	h.sheds = 0
	h.drops = 0
	h.statsMu.Unlock()

	var newPasses, joins int64
	if h.room != nil {
		newPasses, joins = h.room.DrainDeltas()
	}

	return queue.NodeStats{
		Requests:  reqs,
		Sheds:     sheds,
		Drops:     drops,
		NewPasses: newPasses,
		Joins:     joins,
	}
}

// ServeHTTP routes Turnstile health/room endpoints, pass checks, gate admission, and upstream proxying.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__turnstile/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if r.URL.Path == "/__turnstile/busy.css" {
		css, err := busyFS.ReadFile("busy.css")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(css)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/__turnstile/") && h.room != nil {
		h.room.ServeHTTP(w, r)
		return
	}

	mode := h.Mode()
	if mode == "off" {
		h.incMetric("proxied")
		h.rp.ServeHTTP(w, r)
		return
	}

	if h.isBypassed(r.URL.Path) {
		h.proxyThroughGate(w, r, "bypass", nil)
		return
	}

	if mode == "limiter" || h.room == nil || h.keys == nil {
		h.proxyThroughGate(w, r, "proxied", nil)
		return
	}

	now := h.clk.Now()
	if passTok, _, ok := h.verifyIncomingPass(r, now); ok {
		if h.state != nil {
			h.state.RecordActive(passTok.Sid)
		}
		var onAdmit func()
		if now.Unix()-passTok.Seen > 60 {
			claims := passTok
			claims.Seen = now.Unix()
			onAdmit = func() {
				if signed, err := h.keys.SignPass(claims); err == nil {
					h.room.WritePassCookie(w, signed)
				}
			}
		}
		h.proxyThroughGate(w, r, "pass_valid", onAdmit)
		return
	}

	var st queue.State
	degraded := false
	if h.state != nil {
		st, degraded, _ = h.state.LocalState()
	}

	if mode == "auto" && !st.RoomActive {
		if degraded {
			h.proxyThroughGate(w, r, "proxied", nil)
			return
		}
		// Room inactive in auto mode: grant auto-pass ONLY if gate admits the request.
		h.proxyThroughGate(w, r, "proxied", func() {
			_, didHash := h.room.EnsureDeviceCookie(w, r)
			sid := token.NewRandomID()
			passTok, err := h.keys.SignPass(token.PassClaims{
				E:    h.cfg.Room.EventID,
				Sid:  sid,
				D:    didHash,
				Iat:  now.Unix(),
				Exp:  now.Add(h.cfg.Room.PassTTL).Unix(),
				Seen: now.Unix(),
			})
			if err == nil {
				h.room.WritePassCookie(w, passTok)
				h.room.RecordNewPass(sid)
			}
		})
		return
	}

	// Waiting room is active (or mode == "always") and visitor lacks a valid pass.
	h.incMetric("room_served")
	if prefersJSON(r) {
		w.Header().Set("Retry-After", "5")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":       "waiting_room_required",
			"retry_after": 5,
		})
		return
	}
	h.room.ServeRoomHTML(w, r)
}

func (h *Handler) verifyIncomingPass(r *http.Request, now time.Time) (token.PassClaims, string, bool) {
	didC, err := r.Cookie(h.cfg.Cookies.Prefix + "did")
	if err != nil || didC.Value == "" {
		return token.PassClaims{}, "", false
	}
	passC, err := r.Cookie(h.cfg.Cookies.Prefix + "pass")
	if err != nil || passC.Value == "" {
		return token.PassClaims{}, "", false
	}
	claims, err := h.keys.VerifyPass(passC.Value, h.cfg.Room.EventID, token.DeviceHash(didC.Value), now, h.cfg.Room.PassIdle)
	if err != nil {
		if h.metrics != nil {
			reason := "bad_sig"
			var inv *token.InvalidError
			if errors.As(err, &inv) {
				reason = inv.Reason
			}
			h.metrics.TokenInvalidTotal.WithLabelValues("ps", reason).Inc()
		}
		return token.PassClaims{}, "", false
	}
	return claims, didC.Value, true
}

func (h *Handler) proxyThroughGate(w http.ResponseWriter, r *http.Request, outcomeLabel string, onAdmit func()) {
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

	if onAdmit != nil {
		onAdmit()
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
