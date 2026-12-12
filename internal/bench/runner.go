package bench

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"turnstile/internal/report"
)

// Executor runs external commands (abstracted for unit testing).
type Executor interface {
	Run(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
	Stream(ctx context.Context, env []string, out io.Writer, name string, args ...string) error
}

type osExecutor struct{}

func (osExecutor) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // Executor invokes controlled docker/git CLIs
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd.CombinedOutput()
}

func (osExecutor) Stream(ctx context.Context, env []string, out io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // Executor invokes controlled docker/git CLIs
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	_, _ = io.Copy(out, stdout)
	return cmd.Wait()
}

// Options configures a single benchmark execution.
type Options struct {
	ScaleUsers float64
	Down       bool
	RepoRoot   string
}

// Runner executes benchmark experiments against the compose stack.
type Runner struct {
	exec     Executor
	repoRoot string
}

// NewRunner creates a Runner rooted at repoRoot.
func NewRunner(repoRoot string) *Runner {
	return &Runner{exec: osExecutor{}, repoRoot: repoRoot}
}

func (r *Runner) composeFiles() []string {
	return []string{
		"-f", filepath.Join(r.repoRoot, "deploy", "compose", "docker-compose.yml"),
		"-f", filepath.Join(r.repoRoot, "deploy", "compose", "docker-compose.bench.yml"),
	}
}

// BuildUpArgs constructs the `docker compose ... up` arguments for spec.
func BuildUpArgs(composeFlags []string, spec Spec) []string {
	args := append([]string{"compose"}, composeFlags...)
	args = append(args, "up", "-d", "--build")
	if spec.Turnstile.Nodes > 0 {
		args = append(args, "--scale", fmt.Sprintf("turnstile=%d", spec.Turnstile.Nodes))
	}
	args = append(args, "redis", "postgres", "gradebook", "haproxy", "prometheus")
	if spec.Turnstile.Nodes > 0 {
		args = append(args, "turnstile")
	}
	return args
}

// BuildCrowdArgs constructs the `docker compose ... run` arguments for crowd.
func BuildCrowdArgs(composeFlags []string, spec Spec, outDir string, scaleUsers float64) []string {
	args := append([]string{"compose"}, composeFlags...)
	if spec.Crowd.Profile == "abuse" {
		return append(args, "run", "--rm", "-v", outDir+":/out", "crowd", "abuse",
			"--target", spec.Target,
			"--admin", "http://turnstile:9091",
			"--out", "/out",
		)
	}
	args = append(args, "run", "--rm", "-v", outDir+":/out", "crowd", "run",
		"--target", spec.Target,
		"--out", "/out",
		"--profile", spec.Crowd.Profile,
		"--scale-users", fmt.Sprintf("%.4f", scaleUsers),
	)
	if spec.Crowd.Users > 0 {
		args = append(args, "--users", strconv.Itoa(spec.Crowd.Users))
	} else {
		args = append(args, "--users", "0")
	}
	if spec.Crowd.Duration > 0 {
		args = append(args, "--duration", spec.Crowd.Duration.String())
	}
	if spec.Crowd.PeakRate > 0 {
		args = append(args, "--peak-rate", fmt.Sprintf("%.4f", spec.Crowd.PeakRate))
	}
	if spec.Crowd.Rate > 0 {
		args = append(args, "--rate", fmt.Sprintf("%.4f", spec.Crowd.Rate))
	}
	if spec.Crowd.SpikeFraction > 0 {
		args = append(args, "--spike-fraction", fmt.Sprintf("%.4f", spec.Crowd.SpikeFraction))
	}
	if spec.Crowd.SpikeSeconds > 0 {
		args = append(args, "--spike-seconds", fmt.Sprintf("%.4f", spec.Crowd.SpikeSeconds))
	}
	if spec.Crowd.BeforeUsers > 0 {
		args = append(args, "--before-users", strconv.Itoa(spec.Crowd.BeforeUsers))
	}
	if spec.Crowd.BeforeSeconds > 0 {
		args = append(args, "--before-seconds", fmt.Sprintf("%.4f", spec.Crowd.BeforeSeconds))
	}
	if spec.Crowd.AfterUsers > 0 {
		args = append(args, "--after-users", strconv.Itoa(spec.Crowd.AfterUsers))
	}
	if spec.Crowd.AfterSeconds > 0 {
		args = append(args, "--after-seconds", fmt.Sprintf("%.4f", spec.Crowd.AfterSeconds))
	}
	if spec.Crowd.Seed > 0 {
		args = append(args, "--seed", strconv.FormatUint(spec.Crowd.Seed, 10))
	}
	if spec.Crowd.IPPool > 0 {
		args = append(args, "--ip-pool", strconv.Itoa(spec.Crowd.IPPool))
	}
	args = append(args, "--queue-abandon", fmt.Sprintf("%.4f", spec.Crowd.QueueAbandon))
	return args
}

// Run executes the complete experiment lifecycle for specPath.
func (r *Runner) Run(ctx context.Context, specPath string, opts Options) (string, error) {
	spec, err := LoadSpec(specPath)
	if err != nil {
		return "", err
	}
	if opts.ScaleUsers <= 0 {
		opts.ScaleUsers = 1.0
	}

	stamp := time.Now().UTC().Format("20060102T150405Z")
	outDir := filepath.Join(r.repoRoot, "results", "runs", stamp+"-"+spec.Name)
	if err := os.MkdirAll(outDir, 0o755); err != nil { //nolint:gosec // controlled output dir
		return "", err
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return "", err
	}

	env := make([]string, 0, len(spec.Turnstile.Env)+len(spec.Gradebook.Env))
	for k, v := range spec.Turnstile.Env {
		env = append(env, k+"="+v)
	}
	for k, v := range spec.Gradebook.Env {
		env = append(env, k+"="+v)
	}

	cf := r.composeFiles()
	fmt.Printf("[%s] bringing up compose stack (turnstile nodes=%d)...\n", spec.Name, spec.Turnstile.Nodes)
	if out, err := r.exec.Run(ctx, env, "docker", BuildUpArgs(cf, spec)...); err != nil {
		return "", fmt.Errorf("compose up: %w\n%s", err, string(out))
	}
	buildCrowdArgs := append([]string{"compose"}, cf...)
	buildCrowdArgs = append(buildCrowdArgs, "build", "crowd")
	if out, err := r.exec.Run(ctx, env, "docker", buildCrowdArgs...); err != nil {
		return "", fmt.Errorf("build crowd: %w\n%s", err, string(out))
	}
	if opts.Down {
		defer func() {
			downArgs := append([]string{"compose"}, cf...)
			downArgs = append(downArgs, "down")
			_, _ = r.exec.Run(context.Background(), env, "docker", downArgs...)
		}()
	}

	if err := waitHealthy(ctx, spec.Turnstile.Nodes > 0); err != nil {
		return "", err
	}

	if err := r.resetState(ctx, cf, env, spec); err != nil {
		return "", err
	}

	if spec.Crowd.Profile == "prequeue" && spec.Crowd.BeforeSeconds > 0 && spec.Turnstile.Nodes > 0 {
		// Wait offset: ~4.5s covers turnstile recreate + healthz check + crowd container spawn.
		opensAt := time.Now().UTC().Add(time.Duration(spec.Crowd.BeforeSeconds*float64(time.Second)) + 4500*time.Millisecond)
		env = append(env, "TURNSTILE_ROOM_OPENS_AT="+opensAt.Format(time.RFC3339))
		upTS := append([]string{"compose"}, cf...)
		upTS = append(upTS, "up", "-d", "--no-build", "--force-recreate", "--scale", fmt.Sprintf("turnstile=%d", spec.Turnstile.Nodes), "turnstile")
		if out, err := r.exec.Run(ctx, env, "docker", upTS...); err != nil {
			return "", fmt.Errorf("recreate prequeue turnstile: %w\n%s", err, string(out))
		}
		if err := waitHealthy(ctx, true); err != nil {
			return "", err
		}
	}

	statsStop := make(chan struct{})
	var statsWg sync.WaitGroup
	statsWg.Add(1)
	go func() {
		defer statsWg.Done()
		r.sampleDockerStats(ctx, statsStop, filepath.Join(absOut, "docker_stats.csv"))
	}()

	// Stream crowd output and detect CROWD_T0.
	pr, pw := io.Pipe()
	t0Ch := make(chan time.Time, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			fmt.Println(line)
			if strings.HasPrefix(line, "CROWD_T0=") {
				if ms, err := strconv.ParseInt(strings.TrimPrefix(line, "CROWD_T0="), 10, 64); err == nil {
					select {
					case t0Ch <- time.UnixMilli(ms):
					default:
					}
				}
			}
		}
	}()

	actionCtx, cancelActions := context.WithCancel(ctx)
	defer cancelActions()
	go func() {
		select {
		case <-actionCtx.Done():
			return
		case t0 := <-t0Ch:
			r.runActions(actionCtx, cf, env, spec.Actions, t0)
		}
	}()

	runStart := time.Now()
	fmt.Printf("[%s] running crowd (scale=%.2f) -> %s\n", spec.Name, opts.ScaleUsers, absOut)
	crowdErr := r.exec.Stream(ctx, env, pw, "docker", BuildCrowdArgs(cf, spec, absOut, opts.ScaleUsers)...)
	_ = pw.Close()
	cancelActions()
	close(statsStop)
	statsWg.Wait()
	runEnd := time.Now()

	if crowdErr != nil {
		return "", fmt.Errorf("crowd run failed: %w", crowdErr)
	}

	r.exportPrometheus(ctx, absOut, runStart, runEnd)
	if err := r.writeRunMeta(ctx, absOut, spec, opts, stamp); err != nil {
		return "", err
	}

	sum, err := report.GenerateRunReport(absOut)
	if err != nil {
		return "", fmt.Errorf("report: %w", err)
	}
	fmt.Printf("[%s] report complete: served=%.2f%% p99=%.2fms valid=%v\n",
		spec.Name, sum.ServedPct, sum.AppLatencyP99Ms, sum.Valid)
	if len(spec.PassCriteria) > 0 {
		if fails := EvaluatePassCriteria(sum, spec.PassCriteria); len(fails) > 0 {
			fmt.Printf("[%s] pass_criteria warnings: %s\n", spec.Name, strings.Join(fails, "; "))
		} else {
			fmt.Printf("[%s] pass_criteria: ALL PASSED\n", spec.Name)
		}
	}
	return absOut, nil
}

func waitHealthy(ctx context.Context, hasTurnstile bool) error {
	deadline := time.Now().Add(120 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	urls := []string{
		"http://localhost:8081/healthz",
		"http://localhost:9090/-/ready",
		"http://localhost:8080/__haproxy_healthz",
	}
	if hasTurnstile {
		urls = append(urls, "http://localhost:8080/__turnstile/healthz")
	}

	for time.Now().Before(deadline) {
		allOK := true
		for _, u := range urls {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			resp, err := client.Do(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				allOK = false
			}
			if resp != nil {
				_ = resp.Body.Close()
			}
		}
		if allOK {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("timed out waiting 120s for stack health checks")
}

func (r *Runner) resetState(ctx context.Context, cf, env []string, spec Spec) error {
	gbToken := envOrDefault("GB_ADMIN_TOKEN", "dev-gradebook-admin-token-change-me") //nolint:gosec // local compose dev token
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost:9082/admin/reset", nil)
	req.Header.Set("Authorization", "Bearer "+gbToken)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("gradebook reset: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gradebook reset status %d", resp.StatusCode)
	}

	if spec.Turnstile.Nodes > 0 {
		args := append([]string{"compose"}, cf...)
		args = append(args, "run", "--rm", "crowd", "call", "POST", "http://turnstile:9091/admin/reset")
		if out, err := r.exec.Run(ctx, env, "docker", args...); err != nil {
			return fmt.Errorf("turnstile reset: %w\n%s", err, string(out))
		}
		for _, adm := range spec.Turnstile.Admin {
			bodyBytes, _ := json.Marshal(adm.Body)
			callArgs := append([]string{"compose"}, cf...)
			callArgs = append(callArgs, "run", "--rm", "crowd", "call", adm.Method, adm.URL, string(bodyBytes))
			if out, err := r.exec.Run(ctx, env, "docker", callArgs...); err != nil {
				return fmt.Errorf("turnstile admin %s %s: %w\n%s", adm.Method, adm.URL, err, string(out))
			}
		}
	}
	return nil
}

func (r *Runner) runActions(ctx context.Context, cf, env []string, actions []ActionSpec, t0 time.Time) {
	var wg sync.WaitGroup
	for _, act := range actions {
		wg.Add(1)
		go func(a ActionSpec) {
			defer wg.Done()
			wait := time.Until(t0.Add(a.At))
			if wait > 0 {
				t := time.NewTimer(wait)
				defer t.Stop()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
			r.executeAction(ctx, cf, env, a)
		}(act)
	}
	wg.Wait()
}

func (r *Runner) executeAction(ctx context.Context, cf, env []string, a ActionSpec) {
	switch a.Do {
	case "http":
		bodyBytes, _ := json.Marshal(a.Body)
		if strings.Contains(a.URL, "localhost") || strings.Contains(a.URL, "127.0.0.1") {
			req, err := http.NewRequestWithContext(ctx, a.Method, a.URL, strings.NewReader(string(bodyBytes)))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if tok := envOrDefault("GB_ADMIN_TOKEN", "dev-gradebook-admin-token-change-me"); tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			return
		}
		args := append([]string{"compose"}, cf...)
		args = append(args, "run", "--rm", "crowd", "call", a.Method, a.URL, string(bodyBytes))
		_, _ = r.exec.Run(ctx, env, "docker", args...)
	case "compose_restart":
		args := append([]string{"compose"}, cf...)
		args = append(args, "restart", a.Service)
		_, _ = r.exec.Run(ctx, env, "docker", args...)
	case "docker_kill":
		if a.Service == "leader" {
			if name := r.resolveLeaderContainer(ctx, cf); name != "" {
				fmt.Printf("[chaos] killing turnstile leader container %s\n", name)
				_, _ = r.exec.Run(ctx, env, "docker", "kill", name)
			}
			return
		}
		args := append([]string{"compose"}, cf...)
		args = append(args, "kill", a.Service)
		fmt.Printf("[chaos] killing service %s\n", a.Service)
		_, _ = r.exec.Run(ctx, env, "docker", args...)
	case "docker_start":
		if a.Service == "turnstile" || a.Service == "leader" {
			args := append([]string{"compose"}, cf...)
			args = append(args, "up", "-d", "--no-recreate", "turnstile")
			fmt.Printf("[chaos] starting turnstile\n")
			_, _ = r.exec.Run(ctx, env, "docker", args...)
			return
		}
		args := append([]string{"compose"}, cf...)
		args = append(args, "start", a.Service)
		fmt.Printf("[chaos] starting service %s\n", a.Service)
		_, _ = r.exec.Run(ctx, env, "docker", args...)
	}
}

func (r *Runner) resolveLeaderContainer(ctx context.Context, cf []string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost:9090/api/v1/query?query="+url.QueryEscape("turnstile_leader==1"), nil)
	if err != nil {
		return ""
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return ""
	}
	var qRes struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
			} `json:"result"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&qRes)
	_ = resp.Body.Close()
	if len(qRes.Data.Result) == 0 {
		return ""
	}
	inst := qRes.Data.Result[0].Metric["instance"]
	leaderIP, _, _ := strings.Cut(inst, ":")
	if leaderIP == "" {
		return ""
	}

	psArgs := append([]string{"compose"}, cf...)
	psArgs = append(psArgs, "ps", "-q", "turnstile")
	out, err := r.exec.Run(ctx, nil, "docker", psArgs...)
	if err != nil {
		return ""
	}
	for _, cid := range strings.Fields(string(out)) {
		insp, err := r.exec.Run(ctx, nil, "docker", "inspect", "-f", "{{.Name}}|{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", cid)
		if err != nil {
			continue
		}
		parts := strings.SplitN(strings.TrimSpace(string(insp)), "|", 2)
		if len(parts) == 2 && strings.Contains(parts[1], leaderIP) {
			return strings.TrimPrefix(parts[0], "/")
		}
	}
	return ""
}

// EvaluatePassCriteria checks report summary metrics against experiment pass_criteria thresholds.
func EvaluatePassCriteria(sum report.Summary, criteria map[string]float64) []string {
	var fails []string
	for k, v := range criteria {
		switch k {
		case "served_pct_min":
			if sum.ServedPct < v {
				fails = append(fails, fmt.Sprintf("served_pct=%.2f < %.2f", sum.ServedPct, v))
			}
		case "client_timeouts_max":
			if float64(sum.ClientTimeouts) > v {
				fails = append(fails, fmt.Sprintf("client_timeouts=%d > %.0f", sum.ClientTimeouts, v))
			}
		case "app_latency_p99_ms_max":
			if sum.AppLatencyP99Ms > v {
				fails = append(fails, fmt.Sprintf("app_p99=%.2f > %.2f", sum.AppLatencyP99Ms, v))
			}
		case "order_inversions_max":
			if float64(sum.OrderInversions) > v {
				fails = append(fails, fmt.Sprintf("order_inversions=%d > %.0f", sum.OrderInversions, v))
			}
		}
	}
	return fails
}

func (r *Runner) sampleDockerStats(ctx context.Context, stop <-chan struct{}, path string) {
	f, err := os.Create(path) //nolint:gosec // controlled path
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"sec", "service", "container", "cpu_pct", "cpu_limit_pct", "mem_mb"})
	w.Flush()

	limits := map[string]float64{
		"gradebook":  100,
		"postgres":   150,
		"redis":      50,
		"turnstile":  75,
		"haproxy":    150,
		"crowd":      400,
		"prometheus": 50,
	}

	start := time.Now()
	tk := time.NewTicker(5 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tk.C:
			out, err := r.exec.Run(ctx, nil, "docker", "stats", "--no-stream", "--format", "{{.Name}},{{.CPUPerc}},{{.MemUsage}}")
			if err != nil {
				continue
			}
			sec := int(time.Since(start).Seconds())
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				parts := strings.Split(line, ",")
				if len(parts) < 3 {
					continue
				}
				name := strings.TrimSpace(parts[0])
				svc := inferService(name)
				lim := limits[svc]
				cpu := strings.TrimSpace(parts[1])
				mem := strings.Split(strings.TrimSpace(parts[2]), "/")[0]
				_ = w.Write([]string{strconv.Itoa(sec), svc, name, cpu, fmt.Sprintf("%.1f", lim), strings.TrimSpace(mem)})
			}
			w.Flush()
		}
	}
}

func inferService(container string) string {
	for _, svc := range []string{"turnstile", "haproxy", "gradebook", "postgres", "redis", "prometheus", "crowd"} {
		if strings.Contains(container, svc) {
			return svc
		}
	}
	return "other"
}

func (r *Runner) exportPrometheus(ctx context.Context, outDir string, start, end time.Time) {
	queries := map[string]string{
		"prom_gb_workers_busy.csv":    "gradebook_workers_busy",
		"prom_gb_workers_waiting.csv": "gradebook_workers_waiting",
		"prom_gb_db_acquired.csv":     "gradebook_db_pool_acquired",
		"prom_gb_db_waiting.csv":      "gradebook_db_pool_waiting",
		"prom_ts_gate_limit.csv":      "turnstile_gate_limit",
		"prom_ts_gate_inflight.csv":   "turnstile_gate_inflight",
		"prom_ts_room_waiting.csv":    "turnstile_room_waiting",
		"prom_ts_room_admit_rate.csv": "turnstile_room_admit_rate",
	}
	client := &http.Client{Timeout: 10 * time.Second}
	for filename, q := range queries {
		u := fmt.Sprintf("http://localhost:9090/api/v1/query_range?query=%s&start=%d&end=%d&step=1s",
			url.QueryEscape(q), start.Unix(), end.Unix()+1)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		_ = os.WriteFile(filepath.Join(outDir, filename+".json"), raw, 0o600)
	}
}

func (r *Runner) writeRunMeta(ctx context.Context, outDir string, spec Spec, opts Options, stamp string) error {
	commit := "unknown"
	if out, err := r.exec.Run(ctx, nil, "git", "rev-parse", "--short", "HEAD"); err == nil {
		commit = strings.TrimSpace(string(out))
	}
	dockerVer := "unknown"
	if out, err := r.exec.Run(ctx, nil, "docker", "version", "--format", "{{.Server.Version}}"); err == nil {
		dockerVer = strings.TrimSpace(string(out))
	}
	beforeUsers := spec.Crowd.BeforeUsers
	if opts.ScaleUsers != 1.0 && beforeUsers > 0 {
		beforeUsers = max(1, int(float64(beforeUsers)*opts.ScaleUsers+0.5))
	}
	meta := report.RunMeta{
		Experiment:  spec.Name,
		Title:       spec.Title,
		Scaled:      opts.ScaleUsers != 1.0,
		ScaleUsers:  opts.ScaleUsers,
		GitCommit:   commit,
		Timestamp:   stamp,
		Profile:     spec.Crowd.Profile,
		BeforeUsers: beforeUsers,
		Host: map[string]any{
			"os":             runtime.GOOS,
			"arch":           runtime.GOARCH,
			"num_cpu":        runtime.NumCPU(),
			"docker_version": dockerVer,
		},
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "run.json"), data, 0o600)
}

func envOrDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
