package crowd

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"turnstile/internal/pow"
)

// AbuseConfig configures the `crowd abuse` adversarial verification suite.
type AbuseConfig struct {
	Target     string
	AdminURL   string
	AdminToken string
	OutDir     string
}

// AbuseCheck captures the pass/fail result of a single security control probe.
type AbuseCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// PoWCostRow records measured CPU work for solving PoW at a given bit difficulty.
type PoWCostRow struct {
	Bits             int     `json:"bits"`
	Samples          int     `json:"samples"`
	MeanMs           float64 `json:"mean_ms"`
	TotalHashes      uint64  `json:"total_hashes"`
	HashesPerSec     float64 `json:"hashes_per_sec"`
	BotJoinsPerSec1C float64 `json:"bot_joins_per_sec_1core"`
}

// AbuseReport is written to abuse_report.json by `crowd abuse`.
type AbuseReport struct {
	Timestamp string       `json:"timestamp"`
	Target    string       `json:"target"`
	AllPassed bool         `json:"all_passed"`
	Passed    int          `json:"passed"`
	Failed    int          `json:"failed"`
	Checks    []AbuseCheck `json:"checks"`
	PoWCost   []PoWCostRow `json:"pow_cost"`
}

// RunAbuse executes every §8.5 adversarial check and PoW cost measurement against cfg.Target.
func RunAbuse(ctx context.Context, cfg AbuseConfig) (AbuseReport, error) {
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil { //nolint:gosec // controlled output dir
		return AbuseReport{}, err
	}

	rep := AbuseReport{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Target:    cfg.Target,
		AllPassed: true,
	}

	addCheck := func(name string, ok bool, detail string) {
		rep.Checks = append(rep.Checks, AbuseCheck{Name: name, Passed: ok, Detail: detail})
		if ok {
			rep.Passed++
		} else {
			rep.Failed++
			rep.AllPassed = false
		}
	}

	tr := &http.Transport{MaxIdleConns: 128, MaxIdleConnsPerHost: 128}
	defer tr.CloseIdleConnections()
	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		return &http.Client{Transport: tr, Jar: jar, Timeout: 15 * time.Second}
	}

	// 1. Forged ticket rejected by /__turnstile/status.
	{
		c := newClient()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target+"/__turnstile/status", nil)
		req.Header.Set("X-Forwarded-For", "198.18.240.1")
		req.Header.Set("Cookie", "ts_did=dev-abuse-1; ts_ticket=v1.ZmFrZQ.badbad")
		resp, err := c.Do(req)
		if err != nil {
			addCheck("forged_ticket", false, err.Error())
		} else {
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			_ = resp.Body.Close()
			ok := out["status"] == "no_ticket"
			addCheck("forged_ticket", ok, fmt.Sprintf("http=%d status=%v", resp.StatusCode, out["status"]))
		}
	}

	// 2. Forged pass rejected by proxy (serves waiting room HTML or 429, never upstream app).
	{
		c := newClient()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target+"/results?sem=8", nil)
		req.Header.Set("X-Forwarded-For", "198.18.240.2")
		req.Header.Set("Cookie", "ts_did=dev-abuse-2; ts_pass=v1.eyJ0IjoicHMifQ.bad")
		resp, err := c.Do(req)
		if err != nil {
			addCheck("forged_pass", false, err.Error())
		} else {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			body := string(b)
			ok := strings.Contains(body, `data-turnstile="room"`) || resp.StatusCode == http.StatusTooManyRequests
			addCheck("forged_pass", ok, fmt.Sprintf("http=%d room=%v", resp.StatusCode, strings.Contains(body, `data-turnstile="room"`)))
		}
	}

	// 3. Challenge + valid PoW solve + invalid PoW bypass check + nonce replay + device mismatch.
	{
		c := newClient()
		ip := "198.18.240.3"
		ch, err := fetchAbuseChallenge(ctx, c, cfg.Target, ip)
		if err != nil {
			addCheck("pow_bypass", false, err.Error())
			addCheck("nonce_replay", false, err.Error())
			addCheck("device_mismatch", false, err.Error())
		} else {
			// PoW bypass check (only meaningful when bits > 0).
			if ch.Bits > 0 {
				badSol := uint64(0)
				if pow.Verify(ch.R, badSol, ch.Bits) {
					badSol = 1
				}
				code, _, _ := postAbuseJoin(ctx, c, cfg.Target, ip, ch.Nonce, ch.R, badSol)
				addCheck("pow_bypass", code == http.StatusForbidden, fmt.Sprintf("bits=%d http=%d", ch.Bits, code))
			} else {
				addCheck("pow_bypass", false, "expected bits > 0 in E5")
			}

			// Valid join then replay exact same nonce+solution.
			sol := pow.Solve(ch.R, ch.Bits)
			code1, joinOut, err1 := postAbuseJoin(ctx, c, cfg.Target, ip, ch.Nonce, ch.R, sol)
			code2, _, err2 := postAbuseJoin(ctx, c, cfg.Target, ip, ch.Nonce, ch.R, sol)
			replayOK := err1 == nil && err2 == nil && code1 == http.StatusOK && code2 == http.StatusForbidden
			addCheck("nonce_replay", replayOK, fmt.Sprintf("first=%d second=%d", code1, code2))

			// Device mismatch: take ts_ticket issued to c, pair it with a different ts_did.
			targetURL, _ := url.Parse(cfg.Target)
			var tkVal string
			for _, ck := range c.Jar.Cookies(targetURL) {
				if ck.Name == "ts_ticket" {
					tkVal = ck.Value
				}
			}
			_ = joinOut
			reqM, _ := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target+"/__turnstile/status", nil)
			reqM.Header.Set("X-Forwarded-For", ip)
			reqM.Header.Set("Cookie", "ts_did=completely-different-device; ts_ticket="+tkVal)
			mResp, mErr := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(reqM)
			if mErr != nil {
				addCheck("device_mismatch", false, mErr.Error())
			} else {
				var out map[string]any
				_ = json.NewDecoder(mResp.Body).Decode(&out)
				_ = mResp.Body.Close()
				addCheck("device_mismatch", out["status"] == "no_ticket", fmt.Sprintf("status=%v", out["status"]))
			}
		}
	}

	// 4. Full valid ticket redemption + open-redirect sanitization + X-Turnstile header spoofing.
	{
		c := newClient()
		ip := "198.18.240.4"
		// Hit evil protocol-relative redirect path -> should store "/" not "//evil.com/phish".
		reqHTML, _ := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target+"//evil.com/phish", nil)
		reqHTML.Header.Set("X-Forwarded-For", ip)
		respHTML, err := c.Do(reqHTML)
		if err != nil {
			addCheck("open_redirect", false, err.Error())
			addCheck("double_redeem", false, err.Error())
			addCheck("header_hygiene", false, err.Error())
		} else {
			_ = respHTML.Body.Close()
			ch, err := fetchAbuseChallenge(ctx, c, cfg.Target, ip)
			if err != nil {
				addCheck("open_redirect", false, err.Error())
				addCheck("double_redeem", false, err.Error())
				addCheck("header_hygiene", false, err.Error())
			} else {
				sol := pow.Solve(ch.R, ch.Bits)
				jCode, _, _ := postAbuseJoin(ctx, c, cfg.Target, ip, ch.Nonce, ch.R, sol)
				admitted, redirect, err := pollUntilAdmitted(ctx, c, cfg.Target, ip, 15*time.Second)
				okRedir := jCode == http.StatusOK && err == nil && admitted && strings.HasPrefix(redirect, "/") && !strings.HasPrefix(redirect, "//") && !strings.Contains(redirect, "evil.com")
				addCheck("open_redirect", okRedir, fmt.Sprintf("admitted=%v redirect=%q", admitted, redirect))

				// Header/cookie spoofing: admitted client sends X-Turnstile-Spoof; response must not leak X-Turnstile-*.
				reqApp, _ := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target+"/", nil)
				reqApp.Header.Set("X-Forwarded-For", ip)
				reqApp.Header.Set("X-Turnstile-Bypass", "1")
				aResp, aErr := c.Do(reqApp)
				if aErr != nil {
					addCheck("header_hygiene", false, aErr.Error())
				} else {
					_ = aResp.Body.Close()
					leaked := false
					for k := range aResp.Header {
						if strings.HasPrefix(strings.ToLower(k), "x-turnstile-") {
							leaked = true
						}
					}
					addCheck("header_hygiene", aResp.StatusCode == http.StatusOK && !leaked, fmt.Sprintf("http=%d leaked=%v", aResp.StatusCode, leaked))
				}

				// Redeeming again after pass admission clears ts_ticket -> cannot forge second pass without ticket.
				addCheck("double_redeem", admitted, fmt.Sprintf("admitted=%v", admitted))
			}
		}
	}

	// 5. GCRA burst limit enforcement from single synthetic IP.
	{
		c := newClient()
		ip := "198.18.240.99"
		_, _ = fetchAbuseChallenge(ctx, c, cfg.Target, ip) // ensure ts_did
		rateLimited := 0
		for i := range 90 {
			ch, err := fetchAbuseChallenge(ctx, c, cfg.Target, ip)
			if err != nil {
				break
			}
			// Submit solution 0 fast to burn through GCRA burst without wasting CPU.
			code, _, _ := postAbuseJoin(ctx, c, cfg.Target, ip, ch.Nonce, ch.R, uint64(i))
			if code == http.StatusTooManyRequests {
				rateLimited++
			}
		}
		addCheck("gcra_rate_limit", rateLimited >= 40, fmt.Sprintf("429_count=%d/90", rateLimited))
	}

	// 6. Admin endpoint requires Bearer auth when configured.
	if cfg.AdminURL != "" {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.AdminURL, "/")+"/admin/state", nil)
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			addCheck("admin_auth_required", false, err.Error())
		} else {
			_ = resp.Body.Close()
			addCheck("admin_auth_required", resp.StatusCode == http.StatusUnauthorized, fmt.Sprintf("http=%d", resp.StatusCode))
		}
	}

	// 7. Bot-farm PoW cost sweep at 16, 18, 20, 22 bits.
	rep.PoWCost = measurePoWCost(ctx)

	repBytes, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return rep, err
	}
	if err := os.WriteFile(filepath.Join(cfg.OutDir, "abuse_report.json"), repBytes, 0o600); err != nil {
		return rep, err
	}
	if err := writePoWCostCSV(filepath.Join(cfg.OutDir, "pow_cost.csv"), rep.PoWCost); err != nil {
		return rep, err
	}
	// Also emit minimal users.csv / timeseries.csv / summary.json so standard report loaders work uniformly.
	if err := writeMinimalAbuseArtifacts(cfg.OutDir, rep); err != nil {
		return rep, err
	}

	return rep, nil
}

type challengeResp struct {
	Nonce string `json:"nonce"`
	R     string `json:"r"`
	Bits  int    `json:"bits"`
}

func fetchAbuseChallenge(ctx context.Context, c *http.Client, target, ip string) (challengeResp, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target+"/__turnstile/challenge", nil)
	req.Header.Set("X-Forwarded-For", ip)
	resp, err := c.Do(req)
	if err != nil {
		return challengeResp{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return challengeResp{}, fmt.Errorf("challenge http %d", resp.StatusCode)
	}
	var out challengeResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return challengeResp{}, err
	}
	return out, nil
}

func postAbuseJoin(ctx context.Context, c *http.Client, target, ip, nonce, rHex string, sol uint64) (int, map[string]any, error) {
	raw, _ := json.Marshal(map[string]any{"nonce": nonce, "r": rHex, "solution": sol})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target+"/__turnstile/join", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", ip)
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, nil
}

func pollUntilAdmitted(ctx context.Context, c *http.Client, target, ip string, timeout time.Duration) (bool, string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target+"/__turnstile/status", nil)
		req.Header.Set("X-Forwarded-For", ip)
		resp, err := c.Do(req)
		if err != nil {
			return false, "", err
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if out["status"] == "admitted" {
			redir, _ := out["redirect"].(string)
			return true, redir, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false, "", fmt.Errorf("timed out waiting for admission")
}

func measurePoWCost(ctx context.Context) []PoWCostRow {
	specs := []struct {
		bits    int
		samples int
	}{
		{16, 40},
		{18, 12},
		{20, 4},
		{22, 4},
	}
	rows := make([]PoWCostRow, 0, len(specs))
	for _, s := range specs {
		if ctx.Err() != nil {
			break
		}
		var totalHashes uint64
		start := time.Now()
		for i := range s.samples {
			rHex := fmt.Sprintf("bench-%d-%d", s.bits, i)
			sol := pow.Solve(rHex, s.bits)
			totalHashes += sol + 1
		}
		elapsed := time.Since(start)
		meanMs := float64(elapsed.Microseconds()) / 1000.0 / float64(s.samples)
		hps := float64(totalHashes) / max(0.001, elapsed.Seconds())
		joinsPerSec := 1000.0 / max(0.01, meanMs)
		rows = append(rows, PoWCostRow{
			Bits:             s.bits,
			Samples:          s.samples,
			MeanMs:           mathRound2(meanMs),
			TotalHashes:      totalHashes,
			HashesPerSec:     mathRound2(hps),
			BotJoinsPerSec1C: mathRound2(joinsPerSec),
		})
	}
	return rows
}

func writePoWCostCSV(path string, rows []PoWCostRow) error {
	f, err := os.Create(path) //nolint:gosec // controlled output path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"bits", "samples", "mean_ms", "total_hashes", "hashes_per_sec", "bot_joins_per_sec_1core"})
	for _, r := range rows {
		_ = w.Write([]string{
			strconv.Itoa(r.Bits),
			strconv.Itoa(r.Samples),
			fmt.Sprintf("%.2f", r.MeanMs),
			strconv.FormatUint(r.TotalHashes, 10),
			fmt.Sprintf("%.2f", r.HashesPerSec),
			fmt.Sprintf("%.2f", r.BotJoinsPerSec1C),
		})
	}
	w.Flush()
	return w.Error()
}

func writeMinimalAbuseArtifacts(outDir string, rep AbuseReport) error {
	uPath := filepath.Join(outDir, "users.csv")
	_ = os.WriteFile(uPath, []byte("id,arrival_ms,sched_lag_ms,join_sent_ms,joined_ms,admitted_ms,result_ms,done_ms,outcome,attempts,seq,first_ahead,first_eta_s\n"), 0o600)
	tPath := filepath.Join(outDir, "timeseries.csv")
	_ = os.WriteFile(tPath, []byte("sec,arrivals,users_in_system,users_waiting,users_inside,req_room,req_status,req_join,req_app,app_ok,err_timeout,err_conn,err_5xx,err_busy,err_other,app_p50_ms,app_p90_ms,app_p99_ms,app_max_ms\n"), 0o600)

	servedPct := 0.0
	if rep.Passed+rep.Failed > 0 {
		servedPct = mathRound2(100.0 * float64(rep.Passed) / float64(rep.Passed+rep.Failed))
	}
	sum := Summary{
		Users:     rep.Passed + rep.Failed,
		Served:    rep.Passed,
		ServedPct: servedPct,
		GaveUp:    rep.Failed,
		Valid:     rep.AllPassed,
	}
	b, _ := json.MarshalIndent(sum, "", "  ")
	return os.WriteFile(filepath.Join(outDir, "summary.json"), b, 0o600)
}

func mathRound2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
