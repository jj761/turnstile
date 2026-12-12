package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"syscall"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/crowd"
	"turnstile/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println(version.String("crowd"))
		return
	}

	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println(version.String("crowd"))
	case "run":
		if err := runLoad(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "crowd run: %v\n", err)
			os.Exit(1)
		}
	case "call":
		if err := runCall(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "crowd call: %v\n", err)
			os.Exit(1)
		}
	case "abuse":
		if err := runAbuse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "crowd abuse: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q (expected run, call, abuse, version)\n", os.Args[1])
		os.Exit(2)
	}
}

func runLoad(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	target := fs.String("target", "http://localhost:8080", "Target base URL")
	outDir := fs.String("out", "results/runs/manual", "Output directory")
	profile := fs.String("profile", "results_day", "Arrival profile: results_day|ramp|steady|prequeue")
	users := fs.Int("users", 0, "Total users (results_day default 50000; 0 = derive from rate/duration for ramp)")
	duration := fs.Duration("duration", 600*time.Second, "Scenario duration")
	peakRate := fs.Float64("peak-rate", 50, "Peak arrival rate (ramp)")
	rate := fs.Float64("rate", 50, "Constant arrival rate (steady)")
	spikeFrac := fs.Float64("spike-fraction", 0.2, "Spike fraction (results_day)")
	spikeSec := fs.Float64("spike-seconds", 30, "Spike window seconds (results_day)")
	beforeUsers := fs.Int("before-users", 0, "Prequeue users before open")
	beforeSec := fs.Float64("before-seconds", 0, "Prequeue seconds before open")
	afterUsers := fs.Int("after-users", 0, "Prequeue users after open")
	afterSec := fs.Float64("after-seconds", 0, "Prequeue seconds after open")
	seed := fs.Uint64("seed", 7, "Deterministic RNG seed")
	ipPool := fs.Int("ip-pool", 5000, "Synthetic IP pool size")
	abandon := fs.Float64("queue-abandon", 0.05, "Probability of leaving queue")
	scaleUsers := fs.Float64("scale-users", 1.0, "Scale user counts and rates for fast iteration")
	dryRun := fs.Bool("dry-run", false, "Run scheduler without HTTP requests to verify lag")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *scaleUsers <= 0 {
		return fmt.Errorf("scale-users must be > 0")
	}
	scaledUsers := *users
	if scaledUsers == 0 && *profile == "results_day" {
		scaledUsers = 50000
	}
	scaledBefore := *beforeUsers
	scaledAfter := *afterUsers
	scaledRate := *rate
	scaledPeak := *peakRate
	if *scaleUsers != 1.0 {
		scaledUsers = max(1, int(math.Round(float64(*users)*(*scaleUsers))))
		if *beforeUsers > 0 {
			scaledBefore = max(1, int(math.Round(float64(*beforeUsers)*(*scaleUsers))))
		}
		if *afterUsers > 0 {
			scaledAfter = max(1, int(math.Round(float64(*afterUsers)*(*scaleUsers))))
		}
		scaledRate = *rate * (*scaleUsers)
		scaledPeak = *peakRate * (*scaleUsers)
	}

	pCfg := crowd.ProfileConfig{
		Profile:       *profile,
		Users:         scaledUsers,
		Duration:      *duration,
		PeakRate:      scaledPeak,
		Rate:          scaledRate,
		SpikeFraction: *spikeFrac,
		SpikeSeconds:  *spikeSec,
		BeforeUsers:   scaledBefore,
		BeforeSeconds: *beforeSec,
		AfterUsers:    scaledAfter,
		AfterSeconds:  *afterSec,
		Seed:          *seed,
	}
	offsets, err := crowd.GenerateArrivals(pCfg)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rec := crowd.NewRecorder(len(offsets))
	runner := crowd.NewRunner(crowd.RunConfig{
		Target:       *target,
		OutDir:       *outDir,
		Profile:      pCfg,
		IPPool:       *ipPool,
		QueueAbandon: *abandon,
		DryRun:       *dryRun,
	}, rec)
	defer runner.Close()

	clk := clock.Real()
	runCtx := ctx
	var cancelRamp context.CancelFunc
	if pCfg.Profile == "ramp" {
		end := clk.Now().Add(pCfg.Duration)
		runner.SetEndTime(end)
		runCtx, cancelRamp = context.WithDeadline(ctx, end.Add(15*time.Second))
		defer cancelRamp()
	}
	crowd.RunSchedule(runCtx, clk, offsets, rec, os.Stdout, runner.RunUser)

	sum, err := rec.WriteFiles(*outDir)
	if err != nil {
		return err
	}
	if !sum.Valid {
		fmt.Fprintf(os.Stderr, "INVALID RUN: %v\n", sum.InvalidReasons)
	}
	fmt.Printf("done: users=%d served=%d (%.2f%%) gave_up=%d left_queue=%d sched_lag_p99=%.2fms valid=%v\n",
		sum.Users, sum.Served, sum.ServedPct, sum.GaveUp, sum.LeftQueue, sum.SchedLagP99Ms, sum.Valid)
	return nil
}

func runCall(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: crowd call <METHOD> <URL> [JSON_BODY]")
	}
	method, rawURL := args[0], args[1]
	var body string
	if len(args) >= 3 {
		body = args[2]
	}
	token := os.Getenv("TURNSTILE_ADMIN_TOKEN")
	if token == "" {
		token = os.Getenv("GB_ADMIN_TOKEN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	code, respBody, err := crowd.CallAdmin(ctx, method, rawURL, body, token)
	if err != nil {
		return err
	}
	fmt.Printf("%d %s\n", code, respBody)
	if code < 200 || code >= 300 {
		return fmt.Errorf("non-2xx status %d", code)
	}
	return nil
}

func runAbuse(args []string) error {
	fs := flag.NewFlagSet("abuse", flag.ContinueOnError)
	target := fs.String("target", "http://localhost:8080", "Target base URL")
	adminURL := fs.String("admin", "http://turnstile:9091", "Turnstile admin URL")
	outDir := fs.String("out", "results/runs/manual-abuse", "Output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rep, err := crowd.RunAbuse(ctx, crowd.AbuseConfig{
		Target:     *target,
		AdminURL:   *adminURL,
		AdminToken: os.Getenv("TURNSTILE_ADMIN_TOKEN"),
		OutDir:     *outDir,
	})
	if err != nil {
		return err
	}
	for _, c := range rep.Checks {
		status := "PASS"
		if !c.Passed {
			status = "FAIL"
		}
		fmt.Printf("[%s] %-20s %s\n", status, c.Name, c.Detail)
	}
	for _, row := range rep.PoWCost {
		fmt.Printf("[POW] bits=%d samples=%d mean=%.2fms hashes/s=%.0f joins/s(1c)=%.1f\n",
			row.Bits, row.Samples, row.MeanMs, row.HashesPerSec, row.BotJoinsPerSec1C)
	}
	if !rep.AllPassed {
		return fmt.Errorf("%d abuse checks failed", rep.Failed)
	}
	return nil
}
