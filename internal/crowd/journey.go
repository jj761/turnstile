package crowd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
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

		outcome := r.runSingleJourney(ctx, client, rng, rollNo, password, clientIP, &userRec)
		userRec.Outcome = outcome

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

func (r *Runner) runSingleJourney(ctx context.Context, client *http.Client, rng *rand.Rand, rollNo, password, clientIP string, rec *UserRecord) string {
	inside := false
	defer func() {
		if inside {
			r.rec.UserLeftInside()
		}
	}()

	enterRoomAndPass := func() string {
		if inside {
			r.rec.UserLeftInside()
			inside = false
		}
		res := r.waitInRoom(ctx, client, rng, clientIP, rec)
		if res == "served" && !inside {
			r.rec.UserEnteredInside()
			inside = true
		}
		return res
	}

	// Step 1: GET / (may serve waiting room HTML if active, or direct app / auto-pass).
	step1Done := false
	for att := 0; att < maxStepAttempts && !step1Done; att++ {
		if ctx.Err() != nil {
			return "incomplete"
		}
		rec.Attempts++
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/", nil, "", clientIP, ClassApp, true)
		if errKind == ErrTimeout {
			rec.ClientTimeouts++
		}
		if errKind == ErrNone && code == http.StatusOK && !strings.Contains(body, `data-turnstile="room"`) && !strings.Contains(body, `data-turnstile="busy"`) {
			step1Done = true
			if !inside {
				r.rec.UserEnteredInside()
				inside = true
			}
			break
		}
		if errKind == ErrNone && strings.Contains(body, `data-turnstile="room"`) {
			outcome := enterRoomAndPass()
			if outcome != "served" {
				return outcome
			}
			step1Done = true
			break
		}
		if !r.think(ctx, rng, time.Second, 3*time.Second) {
			return "incomplete"
		}
	}
	if !step1Done {
		return "gave_up"
	}

	// Step 2: Think 2-5s -> GET /login -> Think 3-8s -> POST /login
	if !r.think(ctx, rng, 2*time.Second, 5*time.Second) {
		return "incomplete"
	}
	ok, att, to := r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/login", nil, "", clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="room"`) {
			if out := enterRoomAndPass(); out != "served" {
				return false, ErrOther
			}
			return false, ErrBusy
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusOK {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	rec.Attempts += att
	rec.ClientTimeouts += to
	if !ok {
		return "gave_up"
	}

	if !r.think(ctx, rng, 3*time.Second, 8*time.Second) {
		return "incomplete"
	}
	form := url.Values{"roll_no": {rollNo}, "password": {password}}.Encode()
	ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodPost, r.cfg.Target+"/login", strings.NewReader(form), "application/x-www-form-urlencoded", clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="room"`) {
			if out := enterRoomAndPass(); out != "served" {
				return false, ErrOther
			}
			return false, ErrBusy
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusSeeOther && code != http.StatusOK && code != http.StatusFound {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	rec.Attempts += att
	rec.ClientTimeouts += to
	if !ok {
		return "gave_up"
	}

	// Step 3: GET /results?sem=8
	ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
		code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/results?sem=8", nil, "", clientIP, ClassApp, true)
		if errKind != ErrNone {
			return false, errKind
		}
		if strings.Contains(body, `data-turnstile="room"`) {
			if out := enterRoomAndPass(); out != "served" {
				return false, ErrOther
			}
			return false, ErrBusy
		}
		if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			return false, ErrBusy
		}
		if code != http.StatusOK || !strings.Contains(body, `data-page="results"`) {
			return false, Err5xx
		}
		return true, ErrNone
	}, rng)
	rec.Attempts += att
	rec.ClientTimeouts += to
	if !ok {
		return "gave_up"
	}
	if rec.ResultMs == 0 {
		rec.ResultMs = time.Now().UnixMilli()
	}

	// Step 4: Think 5-15s, 50% GET /results/marksheet
	if !r.think(ctx, rng, 5*time.Second, 15*time.Second) {
		return "served"
	}
	if rng.Float64() < 0.5 {
		ok, att, to = r.retryStep(ctx, func() (bool, ErrorKind) {
			code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/results/marksheet", nil, "", clientIP, ClassApp, true)
			if errKind != ErrNone {
				return false, errKind
			}
			if strings.Contains(body, `data-turnstile="room"`) {
				if out := enterRoomAndPass(); out != "served" {
					return false, ErrOther
				}
				return false, ErrBusy
			}
			if strings.Contains(body, `data-turnstile="busy"`) || code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
				return false, ErrBusy
			}
			if code != http.StatusOK || !strings.Contains(body, `data-page="marksheet"`) {
				return false, Err5xx
			}
			return true, ErrNone
		}, rng)
		rec.Attempts += att
		rec.ClientTimeouts += to
		if !ok {
			return "gave_up"
		}
	}

	return "served"
}

func (r *Runner) waitInRoom(ctx context.Context, client *http.Client, rng *rand.Rand, clientIP string, rec *UserRecord) string {
	rec.UsedRoom = true
	r.rec.UserEnteredWaiting()
	defer r.rec.UserLeftWaiting()

	var abandonDeadline time.Time
	if r.cfg.QueueAbandon > 0 && rng.Float64() < r.cfg.QueueAbandon {
		abandonDeadline = time.Now().Add(time.Duration(rng.ExpFloat64() * float64(2*time.Minute)))
	}

	joinOnce := func() (map[string]any, string) {
		for att := 0; att < 30; att++ {
			if ctx.Err() != nil {
				return nil, "incomplete"
			}
			if !abandonDeadline.IsZero() && time.Now().After(abandonDeadline) {
				return nil, "left_queue"
			}

			cCode, cBody, cErr := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/__turnstile/challenge", nil, "", clientIP, ClassJoin, false)
			if cErr == ErrTimeout {
				rec.ClientTimeouts++
			}
			if cErr != ErrNone || cCode != http.StatusOK {
				if !r.sleepWait(ctx, 1500*time.Millisecond, abandonDeadline) {
					if !abandonDeadline.IsZero() && time.Now().After(abandonDeadline) {
						return nil, "left_queue"
					}
					return nil, "incomplete"
				}
				continue
			}

			var ch struct {
				Nonce string `json:"nonce"`
				R     string `json:"r"`
				Bits  int    `json:"bits"`
			}
			if err := json.Unmarshal([]byte(cBody), &ch); err != nil {
				continue
			}
			sol := solvePoWNative(ch.R, ch.Bits)

			rec.JoinSentMs = time.Now().UnixMilli()
			jPayload, _ := json.Marshal(map[string]any{"nonce": ch.Nonce, "r": ch.R, "solution": sol})
			jCode, jBody, jErr := r.doReq(ctx, client, http.MethodPost, r.cfg.Target+"/__turnstile/join", bytes.NewReader(jPayload), "application/json", clientIP, ClassJoin, false)
			if jErr == ErrTimeout {
				rec.ClientTimeouts++
			}

			var out map[string]any
			_ = json.Unmarshal([]byte(jBody), &out)
			if jCode == http.StatusOK {
				rec.JoinedMs = time.Now().UnixMilli()
				if seq, ok := jsonInt64(out, "seq"); ok && seq > 0 {
					rec.Seq = seq
				}
				if ahead, ok := jsonInt64(out, "ahead"); ok && rec.FirstAhead == 0 {
					rec.FirstAhead = ahead
				}
				if eta, ok := jsonInt64(out, "eta_seconds"); ok && rec.FirstEtaS == 0 {
					rec.FirstEtaS = eta
				}
				return out, "ok"
			}

			waitMs := int64(2000)
			if ms, ok := jsonInt64(out, "retry_after_ms"); ok && ms > 0 {
				waitMs = ms
			}
			if !r.sleepWait(ctx, time.Duration(waitMs)*time.Millisecond, abandonDeadline) {
				if !abandonDeadline.IsZero() && time.Now().After(abandonDeadline) {
					return nil, "left_queue"
				}
				return nil, "incomplete"
			}
		}
		return nil, "gave_up"
	}

	out, st := joinOnce()
	if st != "ok" {
		return st
	}

outer:
	for {
		status, _ := out["status"].(string)
		switch status {
		case "admitted":
			rec.AdmittedMs = time.Now().UnixMilli()
			redirect, _ := out["redirect"].(string)
			if redirect == "" {
				redirect = "/"
			}
			for att := 0; att < maxStepAttempts; att++ {
				if ctx.Err() != nil {
					return "incomplete"
				}
				code, body, errKind := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+redirect, nil, "", clientIP, ClassApp, true)
				if errKind == ErrTimeout {
					rec.ClientTimeouts++
				}
				if errKind == ErrNone && code == http.StatusOK && !strings.Contains(body, `data-turnstile="room"`) && !strings.Contains(body, `data-turnstile="busy"`) {
					return "served"
				}
				if errKind == ErrNone && strings.Contains(body, `data-turnstile="room"`) {
					// Redirect unexpectedly bounced back to room; re-poll.
					out, st = joinOnce()
					if st != "ok" {
						return st
					}
					continue outer
				}
				if !r.think(ctx, rng, 500*time.Millisecond, 1500*time.Millisecond) {
					return "incomplete"
				}
			}
			return "gave_up"

		case "no_ticket", "ticket_used":
			out, st = joinOnce()
			if st != "ok" {
				return st
			}
			continue
		}

		// waiting / prequeue / unavailable: sleep poll_after_ms then poll /__turnstile/status
		pollMs := int64(2000)
		if ms, ok := jsonInt64(out, "poll_after_ms"); ok && ms > 0 {
			pollMs = ms
		} else if ms, ok := jsonInt64(out, "retry_after_ms"); ok && ms > 0 {
			pollMs = ms
		}
		if !r.sleepWait(ctx, time.Duration(pollMs)*time.Millisecond, abandonDeadline) {
			if !abandonDeadline.IsZero() && time.Now().After(abandonDeadline) {
				return "left_queue"
			}
			return "incomplete"
		}

		sCode, sBody, sErr := r.doReq(ctx, client, http.MethodGet, r.cfg.Target+"/__turnstile/status", nil, "", clientIP, ClassStatus, false)
		if sErr == ErrTimeout {
			rec.ClientTimeouts++
		}
		var nextOut map[string]any
		if err := json.Unmarshal([]byte(sBody), &nextOut); err != nil {
			out = map[string]any{"status": "unavailable", "retry_after_ms": float64(3000)}
			continue
		}
		_ = sCode
		if seq, ok := jsonInt64(nextOut, "seq"); ok && seq > 0 && rec.Seq == 0 {
			rec.Seq = seq
		}
		if ahead, ok := jsonInt64(nextOut, "ahead"); ok && rec.FirstAhead == 0 {
			rec.FirstAhead = ahead
		}
		if eta, ok := jsonInt64(nextOut, "eta_seconds"); ok && rec.FirstEtaS == 0 {
			rec.FirstEtaS = eta
		}
		out = nextOut
	}
}

func (r *Runner) sleepWait(ctx context.Context, d time.Duration, abandonDeadline time.Time) bool {
	if r.cfg.ZeroThink {
		return ctx.Err() == nil && (abandonDeadline.IsZero() || !time.Now().After(abandonDeadline))
	}
	if !abandonDeadline.IsZero() {
		rem := time.Until(abandonDeadline)
		if rem <= 0 {
			return false
		}
		if d > rem {
			d = rem
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return abandonDeadline.IsZero() || !time.Now().After(abandonDeadline)
	}
}

func jsonInt64(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

func solvePoWNative(rHex string, bits int) uint64 {
	if bits <= 0 {
		return 0
	}
	for sol := uint64(0); ; sol++ {
		msg := rHex + ":" + strconv.FormatUint(sol, 10)
		sum := sha256.Sum256([]byte(msg))
		if hasLeadingZeroBits(sum[:], bits) {
			return sol
		}
	}
}

func hasLeadingZeroBits(sum []byte, bits int) bool {
	fullBytes := bits / 8
	remBits := bits % 8
	for i := 0; i < fullBytes && i < len(sum); i++ {
		if sum[i] != 0 {
			return false
		}
	}
	if remBits > 0 && fullBytes < len(sum) {
		mask := byte(0xff) << (8 - remBits)
		if sum[fullBytes]&mask != 0 {
			return false
		}
	}
	return true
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

func (r *Runner) doReq(ctx context.Context, client *http.Client, method, rawURL string, body io.Reader, contentType, clientIP string, class EndpointClass, recordHist bool) (int, string, ErrorKind) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		r.rec.RecordRequest(class, false, ErrOther, 0, false)
		return 0, "", ErrOther
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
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
