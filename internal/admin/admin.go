// Package admin serves the Turnstile admin API, health endpoints, and Prometheus metrics.
package admin

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/proxy"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// StateResponse is returned by GET /admin/state.
type StateResponse struct {
	NodeID        string  `json:"node_id"`
	Mode          string  `json:"mode"`
	RoomActive    bool    `json:"room_active"`
	ServedUpto    int64   `json:"served_upto"`
	Seq           int64   `json:"seq"`
	Waiting       int64   `json:"waiting"`
	AdmitRate     float64 `json:"admit_rate"`
	TicketsPerSec float64 `json:"tickets_per_sec"`
	RedeemRatio   float64 `json:"redeem_ratio"`
	ActiveUsers   int64   `json:"active_users"`
	Leader        string  `json:"leader"`
	GateLimit     int     `json:"gate_limit"`
	GateInflight  int     `json:"gate_inflight"`
	GateWaiters   int     `json:"gate_waiters"`
}

// Server exposes Turnstile's internal admin and observability HTTP endpoints.
type Server struct {
	cfg     config.Config
	proxy   *proxy.Handler
	gate    *gate.Gate
	metrics *metrics.Metrics
}

// New constructs an admin Server.
func New(cfg config.Config, p *proxy.Handler, g *gate.Gate, m *metrics.Metrics) *Server {
	return &Server{
		cfg:     cfg,
		proxy:   p,
		gate:    g,
		metrics: m,
	}
}

// Handler returns the http.Handler for the admin listener.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.cfg.UpstreamURL == nil {
			http.Error(w, "upstream not configured", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	if s.metrics != nil {
		mux.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{}))
	}
	mux.Handle("GET /admin/state", s.requireAuth(s.handleGetState))
	mux.Handle("POST /admin/mode", s.requireAuth(s.handlePostMode))
	mux.Handle("POST /admin/reset", s.requireAuth(s.handlePostReset))
	return mux
}

func (s *Server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminToken != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AdminToken)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	})
}

func (s *Server) handleGetState(w http.ResponseWriter, _ *http.Request) {
	snap := s.gate.Snapshot()
	writeJSON(w, http.StatusOK, StateResponse{
		NodeID:       s.cfg.NodeID,
		Mode:         s.proxy.Mode(),
		RedeemRatio:  1.0,
		GateLimit:    snap.Limit,
		GateInflight: snap.Inflight,
		GateWaiters:  snap.Waiters,
	})
}

func (s *Server) handlePostMode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := s.proxy.SetMode(body.Mode); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"mode": body.Mode})
}

func (s *Server) handlePostReset(w http.ResponseWriter, _ *http.Request) {
	if !s.cfg.AllowReset {
		http.Error(w, "reset disabled", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
