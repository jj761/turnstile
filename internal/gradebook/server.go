package gradebook

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"math"
	randv2 "math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/crypto/bcrypt"
)

//go:embed templates/*.html templates/app.css
var templatesFS embed.FS

const sessionCookieName = "NITSESSION"

// Config controls gradebook server and fragility behavior.
type Config struct {
	Listen        string
	AdminListen   string
	DatabaseURL   string
	Workers       int
	DBPool        int
	NaiveSessions bool
	LiveRank      bool
	BcryptCost    int
	AdminToken    string
}

// ChaosState holds runtime chaos injection parameters.
type ChaosState struct {
	CPUMultiplier  float64 `json:"cpu_multiplier"`
	ExtraLatencyMs int     `json:"extra_latency_ms"`
	ErrorRate      float64 `json:"error_rate"`
}

// Metrics holds Prometheus collectors for gradebook.
type Metrics struct {
	Registry        *prometheus.Registry
	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	WorkersBusy     prometheus.Gauge
	WorkersWaiting  prometheus.Gauge
	DBPoolAcquired  prometheus.Gauge
	DBPoolWaiting   prometheus.Gauge
	SessionsCreated prometheus.Counter
}

// NewMetrics initializes and registers all gradebook Prometheus metrics on a dedicated registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		RequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gradebook_requests_total",
			Help: "Total HTTP requests handled by gradebook.",
		}, []string{"route", "code"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gradebook_request_duration_seconds",
			Help:    "HTTP request latency in seconds.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		}, []string{"route"}),
		WorkersBusy: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gradebook_workers_busy",
			Help: "Current number of busy worker slots.",
		}),
		WorkersWaiting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gradebook_workers_waiting",
			Help: "Current number of requests waiting for a worker slot.",
		}),
		DBPoolAcquired: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gradebook_db_pool_acquired",
			Help: "Current number of acquired DB connections.",
		}),
		DBPoolWaiting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gradebook_db_pool_waiting",
			Help: "Current number of goroutines waiting for a DB connection.",
		}),
		SessionsCreated: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "gradebook_sessions_created_total",
			Help: "Total sessions inserted into the database.",
		}),
	}
	reg.MustRegister(
		m.RequestsTotal,
		m.RequestDuration,
		m.WorkersBusy,
		m.WorkersWaiting,
		m.DBPoolAcquired,
		m.DBPoolWaiting,
		m.SessionsCreated,
	)
	return m
}

// Server serves the gradebook application and chaos admin endpoints.
type Server struct {
	cfg     Config
	store   Store
	metrics *Metrics
	tmpl    *template.Template
	css     []byte
	sem     chan struct{}

	chaosMu sync.RWMutex
	chaos   ChaosState
}

// NewServer constructs a gradebook Server with embedded templates and metrics.
func NewServer(cfg Config, store Store) (*Server, error) {
	if cfg.Workers <= 0 {
		cfg.Workers = 200
	}
	tmpl, err := template.ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	css, err := templatesFS.ReadFile("templates/app.css")
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:     cfg,
		store:   store,
		metrics: NewMetrics(),
		tmpl:    tmpl,
		css:     css,
		sem:     make(chan struct{}, cfg.Workers),
		chaos:   ChaosState{CPUMultiplier: 1.0},
	}, nil
}

// Handler returns the public HTTP handler for gradebook.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /static/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(s.css)
	})
	mux.Handle("GET /{$}", s.withWorker("home", s.handleHome))
	mux.Handle("GET /login", s.withWorker("login_get", s.handleLoginGet))
	mux.Handle("POST /login", s.withWorker("login_post", s.handleLoginPost))
	mux.Handle("GET /results", s.withWorker("results", s.handleResults))
	mux.Handle("GET /results/marksheet", s.withWorker("marksheet", s.handleMarksheet))
	mux.Handle("POST /logout", s.withWorker("logout", s.handleLogout))
	return mux
}

// AdminHandler returns the admin and metrics HTTP handler.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	promHandler := promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		ps := s.store.PoolStats()
		s.metrics.DBPoolAcquired.Set(float64(ps.Acquired))
		s.metrics.DBPoolWaiting.Set(float64(ps.Waiting))
		promHandler.ServeHTTP(w, r)
	})
	mux.Handle("GET /admin/chaos", s.requireAdminAuth(s.handleGetChaos))
	mux.Handle("POST /admin/chaos", s.requireAdminAuth(s.handlePostChaos))
	mux.Handle("POST /admin/reset", s.requireAdminAuth(s.handlePostReset))
	return mux
}

func (s *Server) withWorker(route string, next func(http.ResponseWriter, *http.Request) int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		s.metrics.WorkersWaiting.Inc()
		s.sem <- struct{}{}
		s.metrics.WorkersWaiting.Dec()
		s.metrics.WorkersBusy.Inc()
		defer func() {
			<-s.sem
			s.metrics.WorkersBusy.Dec()
		}()

		chaos := s.getChaos()
		if chaos.ExtraLatencyMs > 0 {
			t := time.NewTimer(time.Duration(chaos.ExtraLatencyMs) * time.Millisecond)
			select {
			case <-r.Context().Done():
				t.Stop()
				s.recordMetrics(route, http.StatusServiceUnavailable, start)
				return
			case <-t.C:
			}
		}
		if chaos.ErrorRate > 0 && randv2.Float64() < chaos.ErrorRate { //nolint:gosec // chaos probability
			http.Error(w, "injected internal error", http.StatusInternalServerError)
			s.recordMetrics(route, http.StatusInternalServerError, start)
			return
		}

		code := next(w, r)
		s.recordMetrics(route, code, start)
	})
}

func (s *Server) recordMetrics(route string, code int, start time.Time) {
	s.metrics.RequestsTotal.WithLabelValues(route, strconv.Itoa(code)).Inc()
	s.metrics.RequestDuration.WithLabelValues(route).Observe(time.Since(start).Seconds())
}

func (s *Server) getChaos() ChaosState {
	s.chaosMu.RLock()
	defer s.chaosMu.RUnlock()
	return s.chaos
}

// CPURepeat returns the rounded cpu_multiplier (>= 1).
func (c ChaosState) CPURepeat() int {
	n := int(math.Round(c.CPUMultiplier))
	if n < 1 {
		return 1
	}
	return n
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) int {
	if s.cfg.NaiveSessions {
		sid, ok := readSessionCookie(r)
		if !ok || sid == "" {
			sid = newSessionID()
			if err := s.store.CreateSession(r.Context(), sid); err != nil {
				http.Error(w, "session store error", http.StatusInternalServerError)
				return http.StatusInternalServerError
			}
			s.metrics.SessionsCreated.Inc()
			setSessionCookie(w, sid)
		}
	}
	s.renderHTML(w, "home.html", http.StatusOK, nil)
	return http.StatusOK
}

func (s *Server) handleLoginGet(w http.ResponseWriter, _ *http.Request) int {
	s.renderHTML(w, "login.html", http.StatusOK, map[string]any{})
	return http.StatusOK
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) int {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return http.StatusBadRequest
	}
	rollNo := strings.TrimSpace(r.FormValue("roll_no"))
	password := r.FormValue("password")
	if rollNo == "" || password == "" {
		s.renderHTML(w, "login.html", http.StatusUnauthorized, map[string]any{"Error": "Invalid credentials"})
		return http.StatusUnauthorized
	}

	st, err := s.store.GetStudentByRoll(r.Context(), rollNo)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.renderHTML(w, "login.html", http.StatusUnauthorized, map[string]any{"Error": "Invalid roll number or password"})
			return http.StatusUnauthorized
		}
		http.Error(w, "database error", http.StatusInternalServerError)
		return http.StatusInternalServerError
	}

	repeat := s.getChaos().CPURepeat()
	var cmpErr error
	for range repeat {
		cmpErr = bcrypt.CompareHashAndPassword([]byte(st.PasswordHash), []byte(password))
	}
	if cmpErr != nil {
		s.renderHTML(w, "login.html", http.StatusUnauthorized, map[string]any{"Error": "Invalid roll number or password"})
		return http.StatusUnauthorized
	}

	sid, ok := readSessionCookie(r)
	if !ok || sid == "" {
		sid = newSessionID()
		s.metrics.SessionsCreated.Inc()
	}
	if err := s.store.UpdateSessionStudent(r.Context(), sid, st.ID); err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return http.StatusInternalServerError
	}
	setSessionCookie(w, sid)
	http.Redirect(w, r, "/results?sem=8", http.StatusSeeOther)
	return http.StatusSeeOther
}

func (s *Server) authenticate(r *http.Request) (int, bool, error) {
	sid, ok := readSessionCookie(r)
	if !ok || sid == "" {
		return 0, false, nil
	}
	sess, err := s.store.GetSession(r.Context(), sid)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if sess.StudentID == nil {
		return 0, false, nil
	}
	return *sess.StudentID, true, nil
}

func (s *Server) handleResults(w http.ResponseWriter, r *http.Request) int {
	studentID, ok, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return http.StatusInternalServerError
	}
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return http.StatusSeeOther
	}

	sem := 8
	if q := r.URL.Query().Get("sem"); q != "" {
		if parsed, err := strconv.Atoi(q); err == nil && parsed >= 1 && parsed <= 8 {
			sem = parsed
		}
	}

	repeat := s.getChaos().CPURepeat()
	var res SemesterResult
	for range repeat {
		res, err = s.store.GetSemesterResult(r.Context(), studentID, sem, s.cfg.LiveRank)
		if err != nil {
			http.Error(w, "query error", http.StatusInternalServerError)
			return http.StatusInternalServerError
		}
	}

	s.renderHTML(w, "results.html", http.StatusOK, res)
	return http.StatusOK
}

func (s *Server) handleMarksheet(w http.ResponseWriter, r *http.Request) int {
	studentID, ok, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return http.StatusInternalServerError
	}
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return http.StatusSeeOther
	}

	repeat := s.getChaos().CPURepeat()
	var sems []SemesterResult
	for range repeat {
		sems, err = s.store.GetMarksheet(r.Context(), studentID, s.cfg.LiveRank)
		if err != nil {
			http.Error(w, "query error", http.StatusInternalServerError)
			return http.StatusInternalServerError
		}
	}

	s.renderHTML(w, "marksheet.html", http.StatusOK, map[string]any{"Semesters": sems})
	return http.StatusOK
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) int {
	if sid, ok := readSessionCookie(r); ok && sid != "" {
		_ = s.store.DeleteSession(r.Context(), sid)
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // local demo portal runs over HTTP
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return http.StatusSeeOther
}

func (s *Server) requireAdminAuth(next http.HandlerFunc) http.Handler {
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

func (s *Server) handleGetChaos(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.getChaos())
}

func (s *Server) handlePostChaos(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var next ChaosState
	s.chaosMu.RLock()
	next = s.chaos
	s.chaosMu.RUnlock()

	if err := json.Unmarshal(body, &next); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if next.CPUMultiplier < 0 {
		next.CPUMultiplier = 1.0
	}
	if next.ExtraLatencyMs < 0 {
		next.ExtraLatencyMs = 0
	}
	if next.ErrorRate < 0 {
		next.ErrorRate = 0
	}
	if next.ErrorRate > 1 {
		next.ErrorRate = 1
	}

	s.chaosMu.Lock()
	s.chaos = next
	s.chaosMu.Unlock()
	writeJSON(w, http.StatusOK, next)
}

func (s *Server) handlePostReset(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ResetSessions(r.Context()); err != nil {
		http.Error(w, "reset failed", http.StatusInternalServerError)
		return
	}
	s.chaosMu.Lock()
	s.chaos = ChaosState{CPUMultiplier: 1.0}
	s.chaosMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

func (s *Server) renderHTML(w http.ResponseWriter, name string, code int, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = s.tmpl.ExecuteTemplate(w, name, data)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func readSessionCookie(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	return c.Value, true
}

func setSessionCookie(w http.ResponseWriter, sid string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // local demo portal runs over HTTP
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// RunHTTP starts both public and admin HTTP servers and shuts them down when ctx cancels.
func (s *Server) RunHTTP(ctx context.Context) error {
	pubSrv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	admSrv := &http.Server{
		Addr:              s.cfg.AdminListen,
		Handler:           s.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		if err := pubSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		if err := admSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pubSrv.Shutdown(shutCtx)
		_ = admSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}
