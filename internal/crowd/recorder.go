package crowd

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// EndpointClass classifies requests for timeseries reporting.
type EndpointClass int

// Endpoint classes tracked in timeseries metrics.
const (
	ClassRoom EndpointClass = iota
	ClassStatus
	ClassJoin
	ClassApp
)

// ErrorKind classifies failed requests.
type ErrorKind int

// Error kinds tracked in timeseries metrics.
const (
	ErrNone ErrorKind = iota
	ErrTimeout
	ErrConn
	Err5xx
	ErrBusy
	ErrOther
)

// UserRecord stores the complete lifecycle timestamps and outcome for one simulated user.
type UserRecord struct {
	ID             int
	ArrivalMs      int64
	SchedLagMs     float64
	JoinSentMs     int64
	JoinedMs       int64
	AdmittedMs     int64
	ResultMs       int64
	DoneMs         int64
	Outcome        string // served | gave_up | left_queue | incomplete
	Attempts       int
	Seq            int64
	FirstAhead     int64
	FirstEtaS      int64
	ClientTimeouts int
	UsedRoom       bool
}

// TimeSeriesRow captures one 1-second bucket of crowd metrics.
type TimeSeriesRow struct {
	Sec           int     `json:"sec"`
	Arrivals      int64   `json:"arrivals"`
	UsersInSystem int64   `json:"users_in_system"`
	UsersWaiting  int64   `json:"users_waiting"`
	UsersInside   int64   `json:"users_inside"`
	ReqRoom       int64   `json:"req_room"`
	ReqStatus     int64   `json:"req_status"`
	ReqJoin       int64   `json:"req_join"`
	ReqApp        int64   `json:"req_app"`
	AppOK         int64   `json:"app_ok"`
	ErrTimeout    int64   `json:"err_timeout"`
	ErrConn       int64   `json:"err_conn"`
	Err5xx        int64   `json:"err_5xx"`
	ErrBusy       int64   `json:"err_busy"`
	ErrOther      int64   `json:"err_other"`
	AppP50Ms      float64 `json:"app_p50_ms"`
	AppP90Ms      float64 `json:"app_p90_ms"`
	AppP99Ms      float64 `json:"app_p99_ms"`
	AppMaxMs      float64 `json:"app_max_ms"`
}

// Summary contains high-level run statistics written by crowd and enriched by report.
type Summary struct {
	Users             int      `json:"users"`
	Served            int      `json:"served"`
	ServedPct         float64  `json:"served_pct"`
	GaveUp            int      `json:"gave_up"`
	LeftQueue         int      `json:"left_queue"`
	Incomplete        int      `json:"incomplete"`
	TimeToResultP50Ms float64  `json:"time_to_result_p50_ms"`
	TimeToResultP90Ms float64  `json:"time_to_result_p90_ms"`
	TimeToResultP99Ms float64  `json:"time_to_result_p99_ms"`
	WaitInRoomP50Ms   float64  `json:"wait_in_room_p50_ms"`
	WaitInRoomP90Ms   float64  `json:"wait_in_room_p90_ms"`
	WaitInRoomP99Ms   float64  `json:"wait_in_room_p99_ms"`
	AppLatencyP50Ms   float64  `json:"app_latency_p50_ms"`
	AppLatencyP95Ms   float64  `json:"app_latency_p95_ms"`
	AppLatencyP99Ms   float64  `json:"app_latency_p99_ms"`
	ClientTimeouts    int      `json:"client_timeouts"`
	PeakUsersInSystem int64    `json:"peak_users_in_system"`
	PeakUsersWaiting  int64    `json:"peak_users_waiting"`
	MaxGoodputRPS     float64  `json:"max_goodput_rps"`
	Sheds             int64    `json:"sheds"`
	EtaAccuracyPct    *float64 `json:"eta_accuracy_pct,omitempty"`
	OrderInversions   int64    `json:"order_inversions"`
	SchedLagP99Ms     float64  `json:"sched_lag_p99_ms"`
	Valid             bool     `json:"valid"`
	InvalidReasons    []string `json:"invalid_reasons,omitempty"`
}

// Recorder collects lock-free per-user records and per-second timeseries metrics.
type Recorder struct {
	users []UserRecord

	arrivals   atomic.Int64
	inSystem   atomic.Int64
	waiting    atomic.Int64
	inside     atomic.Int64
	reqRoom    atomic.Int64
	reqStatus  atomic.Int64
	reqJoin    atomic.Int64
	reqApp     atomic.Int64
	appOK      atomic.Int64
	errTimeout atomic.Int64
	errConn    atomic.Int64
	err5xx     atomic.Int64
	errBusy    atomic.Int64
	errOther   atomic.Int64
	maxLagUs   atomic.Int64

	histMu      sync.Mutex
	secHist     *hdrhistogram.Histogram
	overallHist *hdrhistogram.Histogram

	tsMu sync.Mutex
	rows []TimeSeriesRow
}

// NewRecorder allocates a Recorder for n expected users.
func NewRecorder(n int) *Recorder {
	return &Recorder{
		users:       make([]UserRecord, n),
		secHist:     hdrhistogram.New(1, 60_000_000, 3),
		overallHist: hdrhistogram.New(1, 60_000_000, 3),
	}
}

// RecordUser stores the completed record for user idx (0-based). Safe for concurrent calls with distinct idx.
func (r *Recorder) RecordUser(idx int, rec UserRecord) {
	r.users[idx] = rec
}

// UserStarted increments arrival and active-user gauges.
func (r *Recorder) UserStarted() {
	r.arrivals.Add(1)
	r.inSystem.Add(1)
}

// UserEnteredWaiting updates waiting/inside gauges when a user enters the waiting room.
func (r *Recorder) UserEnteredWaiting() { r.waiting.Add(1) }

// UserLeftWaiting decrements the waiting gauge.
func (r *Recorder) UserLeftWaiting() { r.waiting.Add(-1) }

// UserEnteredInside increments the inside-app gauge.
func (r *Recorder) UserEnteredInside() { r.inside.Add(1) }

// UserLeftInside decrements the inside-app gauge.
func (r *Recorder) UserLeftInside() { r.inside.Add(-1) }

// UserFinished decrements the active-user gauge.
func (r *Recorder) UserFinished() { r.inSystem.Add(-1) }

// ObserveSchedLag records the maximum scheduling lag seen in the current progress window.
func (r *Recorder) ObserveSchedLag(d time.Duration) {
	us := d.Microseconds()
	if us <= 0 {
		return
	}
	for {
		cur := r.maxLagUs.Load()
		if us <= cur {
			return
		}
		if r.maxLagUs.CompareAndSwap(cur, us) {
			return
		}
	}
}

// ResetMaxLagWindow returns and clears the max scheduling lag (ms) since the previous call.
func (r *Recorder) ResetMaxLagWindow() float64 {
	return float64(r.maxLagUs.Swap(0)) / 1000.0
}

// RecordRequest records one HTTP request outcome and optional app latency in microseconds.
func (r *Recorder) RecordRequest(class EndpointClass, ok bool, errKind ErrorKind, durUs int64, recordAppHist bool) {
	switch class {
	case ClassRoom:
		r.reqRoom.Add(1)
	case ClassStatus:
		r.reqStatus.Add(1)
	case ClassJoin:
		r.reqJoin.Add(1)
	case ClassApp:
		r.reqApp.Add(1)
		if ok {
			r.appOK.Add(1)
		}
	}

	switch errKind {
	case ErrTimeout:
		r.errTimeout.Add(1)
	case ErrConn:
		r.errConn.Add(1)
	case Err5xx:
		r.err5xx.Add(1)
	case ErrBusy:
		r.errBusy.Add(1)
	case ErrOther:
		r.errOther.Add(1)
	}

	if recordAppHist {
		if durUs < 1 {
			durUs = 1
		}
		if durUs > 60_000_000 {
			durUs = 60_000_000
		}
		r.histMu.Lock()
		_ = r.secHist.RecordValue(durUs)
		_ = r.overallHist.RecordValue(durUs)
		r.histMu.Unlock()
	}
}

// TickSecond snapshots the current 1-second counters and app-latency histogram.
func (r *Recorder) TickSecond(sec int) TimeSeriesRow {
	r.histMu.Lock()
	h := r.secHist
	r.secHist = hdrhistogram.New(1, 60_000_000, 3)
	r.histMu.Unlock()

	var p50, p90, p99, maxMs float64
	if h.TotalCount() > 0 {
		p50 = float64(h.ValueAtQuantile(50)) / 1000.0
		p90 = float64(h.ValueAtQuantile(90)) / 1000.0
		p99 = float64(h.ValueAtQuantile(99)) / 1000.0
		maxMs = float64(h.Max()) / 1000.0
	}

	row := TimeSeriesRow{
		Sec:           sec,
		Arrivals:      r.arrivals.Swap(0),
		UsersInSystem: r.inSystem.Load(),
		UsersWaiting:  r.waiting.Load(),
		UsersInside:   r.inside.Load(),
		ReqRoom:       r.reqRoom.Swap(0),
		ReqStatus:     r.reqStatus.Swap(0),
		ReqJoin:       r.reqJoin.Swap(0),
		ReqApp:        r.reqApp.Swap(0),
		AppOK:         r.appOK.Swap(0),
		ErrTimeout:    r.errTimeout.Swap(0),
		ErrConn:       r.errConn.Swap(0),
		Err5xx:        r.err5xx.Swap(0),
		ErrBusy:       r.errBusy.Swap(0),
		ErrOther:      r.errOther.Swap(0),
		AppP50Ms:      round2(p50),
		AppP90Ms:      round2(p90),
		AppP99Ms:      round2(p99),
		AppMaxMs:      round2(maxMs),
	}

	r.tsMu.Lock()
	r.rows = append(r.rows, row)
	r.tsMu.Unlock()
	return row
}

// BuildSummary computes Summary from the recorded users and timeseries.
func (r *Recorder) BuildSummary() Summary {
	var s Summary
	s.Users = len(r.users)
	lags := make([]float64, 0, len(r.users))
	ttrs := make([]float64, 0, len(r.users))
	waits := make([]float64, 0, len(r.users))

	for _, u := range r.users {
		lags = append(lags, u.SchedLagMs)
		s.ClientTimeouts += u.ClientTimeouts
		switch u.Outcome {
		case "served":
			s.Served++
			if u.ResultMs > 0 && u.ArrivalMs > 0 {
				ttrs = append(ttrs, float64(u.ResultMs-u.ArrivalMs))
			}
			if u.AdmittedMs > 0 && u.JoinSentMs > 0 {
				waits = append(waits, float64(u.AdmittedMs-u.JoinSentMs))
			}
		case "gave_up":
			s.GaveUp++
		case "left_queue":
			s.LeftQueue++
		default:
			s.Incomplete++
		}
	}

	eligible := s.Users - s.LeftQueue
	if eligible > 0 {
		s.ServedPct = round2(100.0 * float64(s.Served) / float64(eligible))
	}
	s.SchedLagP99Ms = round2(quantileFloat64(lags, 0.99))
	s.TimeToResultP50Ms = round2(quantileFloat64(ttrs, 0.50))
	s.TimeToResultP90Ms = round2(quantileFloat64(ttrs, 0.90))
	s.TimeToResultP99Ms = round2(quantileFloat64(ttrs, 0.99))
	s.WaitInRoomP50Ms = round2(quantileFloat64(waits, 0.50))
	s.WaitInRoomP90Ms = round2(quantileFloat64(waits, 0.90))
	s.WaitInRoomP99Ms = round2(quantileFloat64(waits, 0.99))

	r.histMu.Lock()
	if r.overallHist.TotalCount() > 0 {
		s.AppLatencyP50Ms = round2(float64(r.overallHist.ValueAtQuantile(50)) / 1000.0)
		s.AppLatencyP95Ms = round2(float64(r.overallHist.ValueAtQuantile(95)) / 1000.0)
		s.AppLatencyP99Ms = round2(float64(r.overallHist.ValueAtQuantile(99)) / 1000.0)
	}
	r.histMu.Unlock()

	r.tsMu.Lock()
	for _, row := range r.rows {
		if row.UsersInSystem > s.PeakUsersInSystem {
			s.PeakUsersInSystem = row.UsersInSystem
		}
		if row.UsersWaiting > s.PeakUsersWaiting {
			s.PeakUsersWaiting = row.UsersWaiting
		}
		if float64(row.AppOK) > s.MaxGoodputRPS {
			s.MaxGoodputRPS = float64(row.AppOK)
		}
		s.Sheds += row.ErrBusy
	}
	r.tsMu.Unlock()

	s.Valid = true
	if s.SchedLagP99Ms > 100.0 {
		s.Valid = false
		s.InvalidReasons = append(s.InvalidReasons, fmt.Sprintf("sched_lag_p99_ms=%.2f > 100ms", s.SchedLagP99Ms))
	}
	return s
}

// WriteFiles persists users.csv, timeseries.csv, and summary.json into outDir.
func (r *Recorder) WriteFiles(outDir string) (Summary, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil { //nolint:gosec // standard directory perms
		return Summary{}, fmt.Errorf("mkdir %s: %w", outDir, err)
	}
	if err := r.writeUsersCSV(filepath.Join(outDir, "users.csv")); err != nil {
		return Summary{}, err
	}
	if err := r.writeTimeseriesCSV(filepath.Join(outDir, "timeseries.csv")); err != nil {
		return Summary{}, err
	}
	sum := r.BuildSummary()
	data, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return Summary{}, fmt.Errorf("marshal summary: %w", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "summary.json"), data, 0o600); err != nil {
		return Summary{}, fmt.Errorf("write summary.json: %w", err)
	}
	return sum, nil
}

func (r *Recorder) writeUsersCSV(path string) error {
	f, err := os.Create(path) //nolint:gosec // controlled output path
	if err != nil {
		return fmt.Errorf("create users.csv: %w", err)
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{
		"id", "arrival_ms", "sched_lag_ms", "join_sent_ms", "joined_ms",
		"admitted_ms", "result_ms", "done_ms", "outcome", "attempts",
		"seq", "first_ahead", "first_eta_s",
	}); err != nil {
		return err
	}
	for _, u := range r.users {
		row := []string{
			strconv.Itoa(u.ID),
			strconv.FormatInt(u.ArrivalMs, 10),
			fmt.Sprintf("%.3f", u.SchedLagMs),
			strconv.FormatInt(u.JoinSentMs, 10),
			strconv.FormatInt(u.JoinedMs, 10),
			strconv.FormatInt(u.AdmittedMs, 10),
			strconv.FormatInt(u.ResultMs, 10),
			strconv.FormatInt(u.DoneMs, 10),
			u.Outcome,
			strconv.Itoa(u.Attempts),
			strconv.FormatInt(u.Seq, 10),
			strconv.FormatInt(u.FirstAhead, 10),
			strconv.FormatInt(u.FirstEtaS, 10),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func (r *Recorder) writeTimeseriesCSV(path string) error {
	f, err := os.Create(path) //nolint:gosec // controlled output path
	if err != nil {
		return fmt.Errorf("create timeseries.csv: %w", err)
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{
		"sec", "arrivals", "users_in_system", "users_waiting", "users_inside",
		"req_room", "req_status", "req_join", "req_app", "app_ok",
		"err_timeout", "err_conn", "err_5xx", "err_busy", "err_other",
		"app_p50_ms", "app_p90_ms", "app_p99_ms", "app_max_ms",
	}); err != nil {
		return err
	}
	r.tsMu.Lock()
	rows := append([]TimeSeriesRow(nil), r.rows...)
	r.tsMu.Unlock()

	for _, row := range rows {
		rec := []string{
			strconv.Itoa(row.Sec),
			strconv.FormatInt(row.Arrivals, 10),
			strconv.FormatInt(row.UsersInSystem, 10),
			strconv.FormatInt(row.UsersWaiting, 10),
			strconv.FormatInt(row.UsersInside, 10),
			strconv.FormatInt(row.ReqRoom, 10),
			strconv.FormatInt(row.ReqStatus, 10),
			strconv.FormatInt(row.ReqJoin, 10),
			strconv.FormatInt(row.ReqApp, 10),
			strconv.FormatInt(row.AppOK, 10),
			strconv.FormatInt(row.ErrTimeout, 10),
			strconv.FormatInt(row.ErrConn, 10),
			strconv.FormatInt(row.Err5xx, 10),
			strconv.FormatInt(row.ErrBusy, 10),
			strconv.FormatInt(row.ErrOther, 10),
			fmt.Sprintf("%.2f", row.AppP50Ms),
			fmt.Sprintf("%.2f", row.AppP90Ms),
			fmt.Sprintf("%.2f", row.AppP99Ms),
			fmt.Sprintf("%.2f", row.AppMaxMs),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func quantileFloat64(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	pos := q * float64(len(cp)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return cp[lo]
	}
	frac := pos - float64(lo)
	return cp[lo]*(1-frac) + cp[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
