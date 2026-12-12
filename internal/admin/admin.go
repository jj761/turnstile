// Package admin serves the Turnstile admin API, health endpoints, and Prometheus metrics.
package admin

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"net/http"
	"strings"
	"turnstile/internal/config"
	"turnstile/internal/controller"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/proxy"
	"turnstile/internal/queue"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

//go:embed ui.html
var uiFS embed.FS

// StateResponse is returned by GET /admin/state.
type StateResponse struct {
	NodeID        string  `json:"node_id"`
	Mode          string  `json:"mode"`
	RoomActive    bool    `json:"room_active"`
	Paused        bool    `json:"paused"`
	PrequeuePhase string  `json:"prequeue_phase"`
	ServedUpto    int64   `json:"served_upto"`
	Seq           int64   `json:"seq"`
	Waiting       int64   `json:"waiting"`
	AdmitRate     float64 `json:"admit_rate"`
	MinRate       float64 `json:"min_rate"`
	MaxRate       float64 `json:"max_rate"`
	TicketsPerSec float64 `json:"tickets_per_sec"`
	RedeemRatio   float64 `json:"redeem_ratio"`
	ActiveUsers   int64   `json:"active_users"`
	Leader        string  `json:"leader"`
	IsLeader      bool    `json:"is_leader"`
	GateLimit     int     `json:"gate_limit"`
	GateInflight  int     `json:"gate_inflight"`
	GateWaiters   int     `json:"gate_waiters"`
}

// Option customizes optional cluster dependencies on admin.Server.
type Option func(*Server)

// WithStore attaches a queue.Store for persistent cluster control actions.
func WithStore(st queue.Store) Option {
	return func(s *Server) { s.store = st }
}

// WithRuntime attaches the controller Runtime for live state and leadership inspection.
func WithRuntime(rt *controller.Runtime) Option {
	return func(s *Server) { s.rt = rt }
}

// Server exposes Turnstile's internal admin and observability HTTP endpoints.
type Server struct {
	cfg     config.Config
	proxy   *proxy.Handler
	gate    *gate.Gate
	store   queue.Store
	rt      *controller.Runtime
	metrics *metrics.Metrics
}

// New constructs an admin Server.
func New(cfg config.Config, p *proxy.Handler, g *gate.Gate, m *metrics.Metrics, opts ...Option) *Server {
	s := &Server{
		cfg:     cfg,
		proxy:   p,
		gate:    g,
		metrics: m,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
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
	mux.Handle("POST /admin/pause", s.requireAuth(s.handlePostPause))
	mux.Handle("POST /admin/resume", s.requireAuth(s.handlePostResume))
	mux.Handle("POST /admin/rate", s.requireAuth(s.handlePostRate))
	mux.Handle("POST /admin/reset", s.requireAuth(s.handlePostReset))
	mux.Handle("GET /admin/ui", s.requireAuth(s.handleUI))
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

func (s *Server) handleGetState(w http.ResponseWriter, r *http.Request) {
	snap := s.gate.Snapshot()
	resp := StateResponse{
		NodeID:       s.cfg.NodeID,
		Mode:         s.proxy.Mode(),
		RedeemRatio:  1.0,
		GateLimit:    snap.Limit,
		GateInflight: snap.Inflight,
		GateWaiters:  snap.Waiters,
	}
	if s.rt != nil {
		st, _, _ := s.rt.LocalState()
		resp.Mode = st.Mode
		resp.RoomActive = st.RoomActive
		resp.Paused = st.Paused
		resp.PrequeuePhase = st.PrequeuePhase
		resp.ServedUpto = st.ServedUpto
		resp.Seq = st.Seq
		resp.Waiting = max(int64(0), st.Seq-st.ServedUpto)
		resp.AdmitRate = st.AdmitRate
		resp.MinRate = st.RateMin
		resp.MaxRate = st.RateMax
		resp.TicketsPerSec = st.TicketsPerSec
		resp.RedeemRatio = st.RedeemRatio
		resp.IsLeader = s.rt.IsLeader()
		if resp.IsLeader {
			resp.Leader = s.cfg.NodeID
		}
	}
	if s.store != nil {
		if cnt, err := s.store.ActiveCount(r.Context()); err == nil {
			resp.ActiveUsers = cnt
		}
	}
	writeJSON(w, http.StatusOK, resp)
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
	if s.store != nil {
		if err := s.store.SetMode(r.Context(), body.Mode); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	s.refreshRuntime(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"mode": body.Mode})
}

func (s *Server) handlePostPause(w http.ResponseWriter, r *http.Request) {
	if s.store != nil {
		if err := s.store.SetPaused(r.Context(), true); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	s.refreshRuntime(r.Context())
	writeJSON(w, http.StatusOK, map[string]bool{"paused": true})
}

func (s *Server) handlePostResume(w http.ResponseWriter, r *http.Request) {
	if s.store != nil {
		if err := s.store.SetPaused(r.Context(), false); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	s.refreshRuntime(r.Context())
	writeJSON(w, http.StatusOK, map[string]bool{"paused": false})
}

func (s *Server) handlePostRate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Min float64 `json:"min"`
		Max float64 `json:"max"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if body.Min <= 0 || body.Max < body.Min {
		http.Error(w, "invalid rate bounds", http.StatusBadRequest)
		return
	}
	if s.store != nil {
		if err := s.store.SetRateBounds(r.Context(), body.Min, body.Max); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	s.refreshRuntime(r.Context())
	writeJSON(w, http.StatusOK, map[string]float64{"min": body.Min, "max": body.Max})
}

func (s *Server) handlePostReset(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AllowReset {
		http.Error(w, "reset disabled", http.StatusForbidden)
		return
	}
	if s.store != nil {
		if err := s.store.Reset(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	s.refreshRuntime(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

func (s *Server) handleUI(w http.ResponseWriter, _ *http.Request) {
	b, err := uiFS.ReadFile("ui.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) refreshRuntime(ctx context.Context) {
	if s.rt != nil {
		s.rt.RefreshNow(ctx)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
