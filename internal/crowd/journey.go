package crowd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

var bodyBufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

const maxStepAttempts = 8

// RunConfig configures a crowd load generation run.
type RunConfig struct {
	Target       string
	OutDir       string
	Profile      ProfileConfig
	IPPool       int
	QueueAbandon float64
	DryRun       bool
	ZeroThink    bool // used by unit tests to skip think-time sleeps
}

// Runner executes simulated user journeys against a target HTTP server.
type Runner struct {
	cfg       RunConfig
	rec       *Recorder
	client    *http.Client // shares Transport; each user clones with its own CookieJar
	transport *http.Transport
	endTime   time.Time
}

// NewRunner constructs a Runner with the shared high-concurrency HTTP transport.
func NewRunner(cfg RunConfig, rec *Recorder) *Runner {
	if cfg.IPPool <= 0 {
		cfg.IPPool = 5000
	}
	tr := &http.Transport{
		MaxIdleConns:        4000,
		MaxIdleConnsPerHost: 4000,
		MaxConnsPerHost:     4000,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	return &Runner{
		cfg:       cfg,
		rec:       rec,
		transport: tr,
		client:    &http.Client{Transport: tr, Timeout: 30 * time.Second},
	}
}

// Close releases idle connections held by the shared transport.
func (r *Runner) Close() {
	r.transport.CloseIdleConnections()
}

// SetEndTime sets the cutoff time for looping profiles such as ramp.
func (r *Runner) SetEndTime(t time.Time) {
	r.endTime = t
}

// RunUser executes one virtual student's journey (or loops until endTime for ramp).
func (r *Runner) RunUser(ctx context.Context, idx int, schedTime, actualStart time.Time) {
	r.rec.UserStarted()
	defer r.rec.UserFinished()

	lagMs := float64(actualStart.Sub(schedTime).Microseconds()) / 1000.0
	if lagMs < 0 {
		lagMs = 0
	}

	userRec := UserRecord{
		ID:         idx + 1,
		ArrivalMs:  actualStart.UnixMilli(),
		SchedLagMs: lagMs,
		Outcome:    "incomplete",
	}

	if r.cfg.DryRun {
		userRec.Outcome = "served"
		userRec.Attempts = 1
		userRec.ResultMs = actualStart.UnixMilli()
		userRec.DoneMs = actualStart.UnixMilli()
		r.rec.RecordUser(idx, userRec)
		return
	}

	seed := r.cfg.Profile.Seed
	if seed == 0 {
		seed = 1
	}
	rng := rand.New(rand.NewPCG(seed^uint64(idx+1), uint64(idx+1)*0x9e3779b97f4a7c15)) //nolint:gosec // workload RNG

	studentNum := (idx % 50000) + 1
	rollNo := fmt.Sprintf("NIT2024-%05d", studentNum)
	password := "pass-" + rollNo
	ipIdx := idx % r.cfg.IPPool
	// RFC 2544 benchmark block (198.18.0.0/15) avoids RFC1918 trusted_proxies ranges.
	clientIP := fmt.Sprintf("198.18.%d.%d", (ipIdx/250)+1, (ipIdx%250)+1)

	for {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{
			Transport: r.transport,
			Jar:       jar,
			Timeout:   30 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}

		outcome, attempts, timeouts, resultMs := r.runSingleJourney(ctx, client, rng, rollNo, password, clientIP)
		userRec.Outcome = outcome
		userRec.Attempts += attempts
		userRec.ClientTimeouts += timeouts
		if resultMs > 0 && userRec.ResultMs == 0 {
			userRec.ResultMs = resultMs
		}

		if r.cfg.Profile.Profile != "ramp" || r.endTime.IsZero() || time.Now().After(r.endTime) || ctx.Err() != nil {
			break
		}
		if outcome != "served" {
			break
		}
	}

	userRec.DoneMs = time.Now().UnixMilli()
	r.rec.RecordUser(idx, userRec)
}

func (r *Runner) runSingleJourney(ctx context.Context, client *http.Client, rng *rand.Rand, rollNo, password, clientIP string) (outcome string, attempts, timeouts int, resultMs int64) {
	r.rec.UserEnteredInside()
	defer r.rec.UserLeftInside()

	// Step 1: GET /
	ok, att, to := r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/", nil, clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="room"`) || strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusOK {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	attempts += att
	timeouts += to
	if !ok {
		return "gave_up", attempts, timeouts, 0
	}

	// Step 2: Think 2-5s -> GET /login -> Think 3-8s -> POST /login
	if !r.think(ctx, rng, 2*time.Second, 5*time.Second) {
		return "incomplete", attempts, timeouts, 0
	}
	ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/login", nil, clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusOK {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	attempts += att
	timeouts += to
	if !ok {
		return "gave_up", attempts, timeouts, 0
	}

	if !r.think(ctx, rng, 3*time.Second, 8*time.Second) {
		return "incomplete", attempts, timeouts, 0
	}
	form := url.Values{"roll_no": {rollNo}, "password": {password}}.Encode()
	ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodPost, r.cfg.Target+"/login", strings.NewReader(form), clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusSeeOther && code != http.StatusOK && code != http.StatusFound {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	attempts += att
	timeouts += to
	if !ok {
		return "gave_up", attempts, timeouts, 0
	}

	// Step 3: GET /results?sem=8
	ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/results?sem=8", nil, clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusOK || !strings.Contains(body, `data-page="results"`) {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	attempts += att
	timeouts += to
	if !ok {
		return "gave_up", attempts, timeouts, 0
	}
	resultMs = time.Now().UnixMilli()

	// Step 4: Think 5-15s, 50% GET /results/marksheet
	if !r.think(ctx, rng, 5*time.Second, 15*time.Second) {
		return "served", attempts, timeouts, resultMs
	}
	if rng.Float64() < 0.5 {
		ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
			code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/results/marksheet", nil, clientIP, ClassApp, true)
			if errKind != ErrNone {
				return false, errKind
			}
			if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
				return false, ErrBusy
			}
			if code != http.StatusOK || !strings.Contains(body, `data-page="marksheet"`) {
				return false, Err5xx
			}
			return true, ErrNone
		}, rng)
		attempts += att
		timeouts += to
		if !ok {
			return "gave_up", attempts, timeouts, resultMs
		}
	}

	return "served", attempts, timeouts, resultMs
}

func (r *Runner) retryStep(ctx context.Context, fn func() (bool, ErrorKind), rng *rand.Rand) (ok bool, attempts, timeouts int) {
	for attempts < maxStepAttempts {
		if ctx.Err() != nil {
			return false, attempts, timeouts
		}
		attempts++
		stepOK, errKind := fn()
		if errKind == ErrTimeout {
			timeouts++
		}
		if stepOK {
			return true, attempts, timeouts
		}
		if attempts >= maxStepAttempts {
			return false, attempts, timeouts
		}
		if !r.think(ctx, rng, time.Second, 3*time.Second) {
			return false, attempts, timeouts
		}
	}
	return false, attempts, timeouts
}

func (r *Runner) think(ctx context.Context, rng *rand.Rand, minD, maxD time.Duration) bool {
	if r.cfg.ZeroThink {
		return ctx.Err() == nil
	}
	d := minD
	if maxD > minD {
		d += time.Duration(rng.Float64() * float64(maxD-minD))
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *Runner) doReq(ctx context.Context, client *http.Client, method, rawURL string, body io.Reader, clientIP string, class EndpointClass, recordHist bool) (int, string, ErrorKind) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		r.rec.RecordRequest(class, false, ErrOther, 0, false)
		return 0, "", ErrOther
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if clientIP != "" {
		req.Header.Set("X-Forwarded-For", clientIP)
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		durUs := time.Since(start).Microseconds()
		kind := classifyErr(err)
		r.rec.RecordRequest(class, false, kind, durUs, false)
		return 0, "", kind
	}
	buf := bodyBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	_, readErr := buf.ReadFrom(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	durUs := time.Since(start).Microseconds()
	if readErr != nil {
		bodyBufPool.Put(buf)
		kind := classifyErr(readErr)
		r.rec.RecordRequest(class, false, kind, durUs, false)
		return resp.StatusCode, "", kind
	}
	bodyStr := buf.String()
	bodyBufPool.Put(buf)

	errKind := ErrNone
	ok := resp.StatusCode >= 200 && resp.StatusCode < 400
	if resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests {
		errKind = ErrBusy
	} else if resp.StatusCode >= 500 {
		errKind = Err5xx
	}
	r.rec.RecordRequest(class, ok, errKind, durUs, recordHist && ok)
	return resp.StatusCode, bodyStr, errKind
}

func classifyErr(err error) ErrorKind {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return ErrTimeout
	}
	return ErrConn
}

// CallAdmin executes a single HTTP request with bearer auth from env, used by bench via compose run.
func CallAdmin(ctx context.Context, method, rawURL, jsonBody, token string) (int, string, error) {
	var bodyReader io.Reader
	if jsonBody != "" {
		bodyReader = strings.NewReader(jsonBody)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), rawURL, bodyReader)
	if err != nil {
		return 0, "", fmt.Errorf("build request: %w", err)
	}
	if jsonBody != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("do request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, "", fmt.Errorf("read response: %w", err)
	}
	return resp.StatusCode, string(raw), nil
}
