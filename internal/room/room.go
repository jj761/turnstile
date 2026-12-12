// Package room implements Turnstile's waiting-room HTTP endpoints, cookie helpers, and embedded UI.
package room

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"math"
	"net"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/metrics"
	"turnstile/internal/queue"
	"turnstile/internal/token"
)

//go:embed web/*
var webFS embed.FS

// PoW abstracts challenge difficulty computation and verification.
type PoW interface {
	Difficulty(joinRate float64) int
	Verify(r string, solution uint64, bits int) bool
}

// StateProvider supplies cached cluster state and active-user tracking.
type StateProvider interface {
	LocalState() (st queue.State, degraded bool, lastRefresh time.Time)
	RecordActive(sid string)
}

// Handler serves Turnstile waiting-room pages, API endpoints, and embedded assets.
type Handler struct {
	cfg     config.Config
	clk     clock.Clock
	store   queue.Store
	keys    *token.KeyRing
	state   StateProvider
	pow     PoW
	ipKeyFn func(*http.Request) string
	metrics *metrics.Metrics

	roomTmpl *template.Template
	assets   map[string]assetEntry
	mux      *http.ServeMux

	newPasses atomic.Int64
	joins     atomic.Int64
}

type assetEntry struct {
	data        []byte
	contentType string
}

type noopPoW struct{}

func (noopPoW) Difficulty(float64) int                   { return 0 }
func (noopPoW) Verify(_ string, _ uint64, bits int) bool { return bits == 0 }

// Option customizes optional dependencies on room.Handler.
type Option func(*Handler)

// WithPoW sets a custom PoW difficulty calculator and verifier.
func WithPoW(p PoW) Option {
	return func(h *Handler) {
		if p != nil {
			h.pow = p
		}
	}
}

// WithIPKeyFunc sets the client IP bucketing function for GCRA join rate limiting.
func WithIPKeyFunc(fn func(*http.Request) string) Option {
	return func(h *Handler) {
		if fn != nil {
			h.ipKeyFn = fn
		}
	}
}

// WithStateProvider attaches a controller Runtime (or test fake) to the room handler.
func WithStateProvider(sp StateProvider) Option {
	return func(h *Handler) {
		h.state = sp
	}
}

// New constructs a room.Handler serving embedded waiting-room UI and endpoints.
func New(cfg config.Config, store queue.Store, keys *token.KeyRing, clk clock.Clock, m *metrics.Metrics, opts ...Option) (*Handler, error) {
	if clk == nil {
		clk = clock.Real()
	}
	tmpl, err := template.ParseFS(webFS, "web/room.html")
	if err != nil {
		return nil, err
	}

	assets := make(map[string]assetEntry, 4)
	for _, spec := range []struct {
		name string
		ct   string
	}{
		{"room.css", "text/css; charset=utf-8"},
		{"room.js", "application/javascript; charset=utf-8"},
		{"pow-worker.js", "application/javascript; charset=utf-8"},
		{"sha256.js", "application/javascript; charset=utf-8"},
	} {
		b, err := webFS.ReadFile("web/" + spec.name)
		if err != nil {
			return nil, err
		}
		assets[spec.name] = assetEntry{data: b, contentType: spec.ct}
	}

	h := &Handler{
		cfg:      cfg,
		clk:      clk,
		store:    store,
		keys:     keys,
		pow:      noopPoW{},
		ipKeyFn:  defaultIPKey,
		metrics:  m,
		roomTmpl: tmpl,
		assets:   assets,
	}
	for _, opt := range opts {
		opt(h)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /__turnstile/assets/", h.handleAsset)
	mux.HandleFunc("GET /__turnstile/challenge", h.handleChallenge)
	mux.HandleFunc("POST /__turnstile/join", h.handleJoin)
	mux.HandleFunc("GET /__turnstile/status", h.handleStatus)
	h.mux = mux
	return h, nil
}

// ServeHTTP dispatches /__turnstile/* API and asset requests.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// SetStateProvider attaches the controller runtime after construction.
func (h *Handler) SetStateProvider(sp StateProvider) {
	h.state = sp
}

// DrainDeltas returns and resets per-node new_passes and joins counts since the previous call.
func (h *Handler) DrainDeltas() (newPasses, joins int64) {
	return h.newPasses.Swap(0), h.joins.Swap(0)
}

// RecordNewPass increments the new-passes delta and records the sid in HLL tracking.
func (h *Handler) RecordNewPass(sid string) {
	h.newPasses.Add(1)
	if h.state != nil && sid != "" {
		h.state.RecordActive(sid)
	}
}

// ServeRoomHTML writes the self-contained waiting-room HTML page (CSP locked, no-store).
func (h *Handler) ServeRoomHTML(w http.ResponseWriter, r *http.Request) {
	_, _ = h.EnsureDeviceCookie(w, r)

	ret := SafeReturnForRequest(r)
	if ret != "/" {
		h.setCookie(w, h.cookieName("ret"), ret, 30*time.Minute)
	}

	var buf bytes.Buffer
	_ = h.roomTmpl.ExecuteTemplate(&buf, "room.html", map[string]any{
		"Title":    h.cfg.Room.Branding.Title,
		"Message":  h.cfg.Room.Branding.Message,
		"EventID":  h.cfg.Room.EventID,
		"ReturnTo": ret,
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// EnsureDeviceCookie reads ts_did or issues a fresh opaque device ID cookie.
func (h *Handler) EnsureDeviceCookie(w http.ResponseWriter, r *http.Request) (did, didHash string) {
	if c, err := r.Cookie(h.cookieName("did")); err == nil && c.Value != "" {
		return c.Value, token.DeviceHash(c.Value)
	}
	did = token.NewDeviceID()
	h.setCookie(w, h.cookieName("did"), did, h.cfg.Room.TicketTTL+h.cfg.Room.PassTTL)
	return did, token.DeviceHash(did)
}

// WritePassCookie sets the signed pass cookie on w.
func (h *Handler) WritePassCookie(w http.ResponseWriter, passTok string) {
	h.setCookie(w, h.cookieName("pass"), passTok, h.cfg.Room.PassTTL)
}

func (h *Handler) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := path.Base(strings.TrimPrefix(r.URL.Path, "/__turnstile/assets/"))
	entry, ok := h.assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", entry.contentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(entry.data)
}

func (h *Handler) handleChallenge(w http.ResponseWriter, r *http.Request) {
	_, didHash := h.EnsureDeviceCookie(w, r)
	now := h.clk.Now()

	st, _, _ := h.readClusterState(r.Context())
	bits := 0
	if h.cfg.PoW.Enabled {
		bits = h.pow.Difficulty(st.TicketsPerSec)
	}
	if h.metrics != nil {
		h.metrics.PoWDifficultyBits.Set(float64(bits))
	}

	rHex := token.NewRandomID()
	nonce, err := h.keys.SignNonce(h.cfg.Room.EventID, rHex, didHash, bits, now.Add(2*time.Minute))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign_nonce_failed"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"nonce": nonce,
		"r":     rHex,
		"bits":  bits,
	})
}

type joinRequest struct {
	Nonce    string `json:"nonce"`
	R        string `json:"r"`
	Solution uint64 `json:"solution"`
}

func (h *Handler) handleJoin(w http.ResponseWriter, r *http.Request) {
	now := h.clk.Now()
	st, degraded, _ := h.readClusterState(r.Context())

	// If room is inactive (and not forced 'always'), grant immediate pass without touching Redis queue.
	if !st.RoomActive && st.Mode != "always" && !degraded {
		_, didHash := h.EnsureDeviceCookie(w, r)
		sid := token.NewRandomID()
		passTok, err := h.keys.SignPass(token.PassClaims{
			E:    h.cfg.Room.EventID,
			Sid:  sid,
			D:    didHash,
			Iat:  now.Unix(),
			Exp:  now.Add(h.cfg.Room.PassTTL).Unix(),
			Seen: now.Unix(),
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign_pass_failed"})
			return
		}
		h.WritePassCookie(w, passTok)
		h.RecordNewPass(sid)
		h.incJoin("inactive")
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "admitted",
			"seq":      0,
			"redirect": h.returnCookieOrRoot(r),
		})
		return
	}

	// 1. Per-IP GCRA rate limit check.
	ipKey := h.ipKeyFn(r)
	allowed, retryAfter, err := h.store.AllowJoin(r.Context(), ipKey, h.cfg.RateLimit.JoinPerMinute, h.cfg.RateLimit.JoinBurst)
	if err != nil {
		h.incStoreError("allow_join")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":         "unavailable",
			"retry_after_ms": 3000,
		})
		return
	}
	if !allowed {
		h.incJoin("ratelimit")
		ms := max(1000, int(retryAfter.Milliseconds()))
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":          "rate_limited",
			"retry_after_ms": ms,
		})
		return
	}

	// 2. Parse request body.
	var body joinRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}

	didCookie, err := r.Cookie(h.cookieName("did"))
	if err != nil || didCookie.Value == "" {
		h.incJoin("pow_fail")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing_device_cookie"})
		return
	}
	didHash := token.DeviceHash(didCookie.Value)

	// 3. Verify nonce token, PoW solution, and one-time nonce consumption.
	nc, err := h.keys.VerifyNonce(body.Nonce, h.cfg.Room.EventID, didHash, now)
	if err != nil {
		h.recordTokenInvalid("nc", err)
		h.incJoin("pow_fail")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid_challenge"})
		return
	}
	if body.R != "" && body.R != nc.R {
		h.incJoin("pow_fail")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "challenge_mismatch"})
		return
	}
	if nc.B > 0 && !h.pow.Verify(nc.R, body.Solution, nc.B) {
		h.incJoin("pow_fail")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid_pow"})
		return
	}
	unused, err := h.store.UsePoWNonce(r.Context(), nc.R)
	if err != nil {
		h.incStoreError("use_nonce")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":         "unavailable",
			"retry_after_ms": 3000,
		})
		return
	}
	if !unused {
		h.incJoin("pow_fail")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "nonce_reused"})
		return
	}

	// 4. Join waiting room (idempotent per did_hash via Lua script).
	seq, err := h.store.Join(r.Context(), didHash)
	if err != nil {
		if errors.Is(err, queue.ErrAssigning) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":         "unavailable",
				"retry_after_ms": 250,
			})
			return
		}
		h.incStoreError("join")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":         "unavailable",
			"retry_after_ms": 3000,
		})
		return
	}

	tk, err := h.keys.SignTicket(h.cfg.Room.EventID, seq, didHash, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign_ticket_failed"})
		return
	}
	h.setCookie(w, h.cookieName("ticket"), tk, h.cfg.Room.TicketTTL)
	h.joins.Add(1)
	h.incJoin("ok")

	if seq == 0 {
		opensIn := 0
		if !h.cfg.OpensAtTime.IsZero() && h.cfg.OpensAtTime.After(now) {
			opensIn = int(math.Ceil(h.cfg.OpensAtTime.Sub(now).Seconds()))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":           "prequeue",
			"seq":              0,
			"opens_in_seconds": opensIn,
			"poll_after_ms":    prequeuePollMs(opensIn),
		})
		return
	}

	ahead := max(int64(0), seq-st.ServedUpto)
	eta := etaSeconds(ahead, st.AdmitRate)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "waiting",
		"seq":           seq,
		"served_upto":   st.ServedUpto,
		"ahead":         ahead,
		"eta_seconds":   eta,
		"poll_after_ms": pollIntervalMs(ahead, st.AdmitRate),
	})
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	now := h.clk.Now()
	st, degraded, _ := h.readClusterState(r.Context())
	if degraded {
		h.incStatus("unavailable")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":         "unavailable",
			"retry_after_ms": 3000,
		})
		return
	}

	didCookie, err := r.Cookie(h.cookieName("did"))
	if err != nil || didCookie.Value == "" {
		h.incStatus("no_ticket")
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "no_ticket",
			"poll_after_ms": 2000,
		})
		return
	}
	didHash := token.DeviceHash(didCookie.Value)

	tkCookie, err := r.Cookie(h.cookieName("ticket"))
	if err != nil || tkCookie.Value == "" {
		h.incStatus("no_ticket")
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "no_ticket",
			"poll_after_ms": 2000,
		})
		return
	}

	claims, err := h.keys.VerifyTicket(tkCookie.Value, h.cfg.Room.EventID, didHash, now, h.cfg.Room.TicketTTL)
	if err != nil {
		h.recordTokenInvalid("tk", err)
		h.incStatus("no_ticket")
		h.clearCookie(w, h.cookieName("ticket"))
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "no_ticket",
			"poll_after_ms": 2000,
		})
		return
	}

	// Pre-queue transition: look up whether lottery has assigned a real seq to this device.
	if claims.S == 0 {
		assigned, ok, err := h.store.LookupDevice(r.Context(), didHash)
		if err != nil {
			h.incStoreError("lookup_device")
			h.incStatus("unavailable")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":         "unavailable",
				"retry_after_ms": 3000,
			})
			return
		}
		if ok && assigned > 0 {
			claims.S = assigned
			if newTk, err := h.keys.SignTicket(h.cfg.Room.EventID, assigned, didHash, now); err == nil {
				h.setCookie(w, h.cookieName("ticket"), newTk, h.cfg.Room.TicketTTL)
			}
		} else {
			opensIn := 0
			if !h.cfg.OpensAtTime.IsZero() && h.cfg.OpensAtTime.After(now) {
				opensIn = int(math.Ceil(h.cfg.OpensAtTime.Sub(now).Seconds()))
			}
			h.incStatus("prequeue")
			writeJSON(w, http.StatusOK, map[string]any{
				"status":           "prequeue",
				"seq":              0,
				"opens_in_seconds": opensIn,
				"poll_after_ms":    prequeuePollMs(opensIn),
			})
			return
		}
	}

	// Admitted when seq <= served_upto OR room drained & deactivated while in queue.
	if claims.S <= st.ServedUpto || (!st.RoomActive && st.Mode != "always") {
		sid := h.keys.DeriveSID(h.cfg.Room.EventID, claims.S, didHash)
		if claims.S <= st.ServedUpto {
			redeemed, err := h.store.Redeem(r.Context(), claims.S, sid)
			if err != nil {
				h.incStoreError("redeem")
				h.incStatus("unavailable")
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"status":         "unavailable",
					"retry_after_ms": 3000,
				})
				return
			}
			if !redeemed {
				h.incStatus("ticket_used")
				h.incRedeem("duplicate")
				h.clearCookie(w, h.cookieName("ticket"))
				writeJSON(w, http.StatusConflict, map[string]any{
					"status": "ticket_used",
					"seq":    claims.S,
				})
				return
			}
			h.incRedeem("ok")
		}

		passTok, err := h.keys.SignPass(token.PassClaims{
			E:    h.cfg.Room.EventID,
			Sid:  sid,
			D:    didHash,
			Iat:  now.Unix(),
			Exp:  now.Add(h.cfg.Room.PassTTL).Unix(),
			Seen: now.Unix(),
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign_pass_failed"})
			return
		}

		redirect := h.returnCookieOrRoot(r)
		h.WritePassCookie(w, passTok)
		h.clearCookie(w, h.cookieName("ticket"))
		h.clearCookie(w, h.cookieName("ret"))
		h.RecordNewPass(sid)
		h.incStatus("admitted")

		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "admitted",
			"seq":      claims.S,
			"redirect": redirect,
		})
		return
	}

	ahead := claims.S - st.ServedUpto
	eta := etaSeconds(ahead, st.AdmitRate)
	h.incStatus("waiting")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "waiting",
		"seq":           claims.S,
		"served_upto":   st.ServedUpto,
		"ahead":         ahead,
		"eta_seconds":   eta,
		"poll_after_ms": pollIntervalMs(ahead, st.AdmitRate),
	})
}

func (h *Handler) readClusterState(ctx context.Context) (queue.State, bool, time.Time) {
	if h.state != nil {
		return h.state.LocalState()
	}
	if h.store == nil {
		return queue.State{Mode: h.cfg.Mode, RedeemRatio: 1.0}, true, h.clk.Now()
	}
	st, err := h.store.ReadState(ctx)
	if err != nil {
		return queue.State{Mode: h.cfg.Mode, RedeemRatio: 1.0}, true, h.clk.Now()
	}
	return st, false, h.clk.Now()
}

func (h *Handler) returnCookieOrRoot(r *http.Request) string {
	c, err := r.Cookie(h.cookieName("ret"))
	if err != nil {
		return "/"
	}
	return ValidateReturnPath(c.Value)
}

func (h *Handler) cookieName(suffix string) string {
	return h.cfg.Cookies.Prefix + suffix
}

func (h *Handler) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	//nolint:gosec // Secure flag is driven by cfg.Cookies.Secure for local HTTP dev vs HTTPS prod.
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   h.cfg.Cookies.Secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) clearCookie(w http.ResponseWriter, name string) {
	//nolint:gosec // Secure flag is driven by cfg.Cookies.Secure.
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.cfg.Cookies.Secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) incJoin(result string) {
	if h.metrics != nil {
		h.metrics.JoinsTotal.WithLabelValues(result).Inc()
	}
}

func (h *Handler) incStatus(state string) {
	if h.metrics != nil {
		h.metrics.StatusRequestsTotal.WithLabelValues(state).Inc()
	}
}

func (h *Handler) incRedeem(result string) {
	if h.metrics != nil {
		h.metrics.RedeemsTotal.WithLabelValues(result).Inc()
	}
}

func (h *Handler) incStoreError(op string) {
	if h.metrics != nil {
		h.metrics.StoreErrorsTotal.WithLabelValues(op).Inc()
	}
}

func (h *Handler) recordTokenInvalid(typ string, err error) {
	if h.metrics == nil || err == nil {
		return
	}
	reason := "bad_sig"
	var inv *token.InvalidError
	if errors.As(err, &inv) {
		reason = inv.Reason
	}
	h.metrics.TokenInvalidTotal.WithLabelValues(typ, reason).Inc()
}

// ValidateReturnPath enforces §6.5 open-redirect safety rules:
// must start with "/", not "//" or "/\", no control chars, length <= 512.
func ValidateReturnPath(raw string) string {
	if raw == "" || len(raw) > 512 {
		return "/"
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, `/\`) {
		return "/"
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b < 0x20 || b == 0x7f || b == '\\' {
			return "/"
		}
	}
	return raw
}

// SafeReturnForRequest returns a validated return path for GET/HEAD requests, else "/".
func SafeReturnForRequest(r *http.Request) string {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "/"
	}
	return ValidateReturnPath(r.URL.RequestURI())
}

func defaultIPKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func etaSeconds(ahead int64, admitRate float64) int {
	if ahead <= 0 {
		return 0
	}
	if admitRate < 1 {
		admitRate = 1
	}
	return int(math.Ceil(float64(ahead) / admitRate))
}

func prequeuePollMs(opensInSec int) int {
	base := 1500
	switch {
	case opensInSec > 10:
		base = 8000
	case opensInSec > 4:
		base = 4000
	}
	return jitterMs(base)
}

func pollIntervalMs(ahead int64, admitRate float64) int {
	eta := etaSeconds(ahead, admitRate)
	base := 20000
	switch {
	case eta <= 5:
		base = 1000
	case eta <= 20:
		base = 3000
	case eta <= 60:
		base = 7000
	}
	return jitterMs(base)
}

func jitterMs(base int) int {
	var b [2]byte
	_, _ = rand.Read(b[:])
	// ±20% jitter.
	v := int(binary.BigEndian.Uint16(b[:])) % 401 // [0, 400]
	factor := 0.8 + float64(v)/1000.0
	return max(300, int(float64(base)*factor))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
