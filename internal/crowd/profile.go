// Package crowd implements the open-arrival load generator and abuse test runner.
package crowd

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"time"
)

// ProfileConfig describes how user arrival offsets are generated.
type ProfileConfig struct {
	Profile       string        `yaml:"profile"`
	Users         int           `yaml:"users"`
	Duration      time.Duration `yaml:"duration"`
	PeakRate      float64       `yaml:"peak_rate"`      // ramp: users/s at end of duration
	Rate          float64       `yaml:"rate"`           // steady: users/s
	SpikeFraction float64       `yaml:"spike_fraction"` // results_day: fraction in spike window
	SpikeSeconds  float64       `yaml:"spike_seconds"`  // results_day: spike window in seconds
	BeforeUsers   int           `yaml:"before_users"`   // prequeue: users before opening
	BeforeSeconds float64       `yaml:"before_seconds"` // prequeue: window before opening
	AfterUsers    int           `yaml:"after_users"`    // prequeue: users after opening
	AfterSeconds  float64       `yaml:"after_seconds"`  // prequeue: window after opening
	Seed          uint64        `yaml:"seed"`
}

// GenerateArrivals computes a sorted slice of arrival offsets from t=0 for the configured profile.
func GenerateArrivals(cfg ProfileConfig) ([]time.Duration, error) {
	seed := cfg.Seed
	if seed == 0 {
		seed = 1
	}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)) //nolint:gosec // deterministic workload RNG, not security

	switch cfg.Profile {
	case "results_day":
		return genResultsDay(cfg, rng)
	case "ramp":
		return genRamp(cfg, rng)
	case "steady":
		return genSteady(cfg, rng)
	case "prequeue":
		return genPrequeue(cfg, rng)
	default:
		return nil, fmt.Errorf("unknown arrival profile %q", cfg.Profile)
	}
}

func genResultsDay(cfg ProfileConfig, rng *rand.Rand) ([]time.Duration, error) {
	if cfg.Users <= 0 {
		return nil, fmt.Errorf("results_day requires users > 0")
	}
	if cfg.Duration <= 0 {
		return nil, fmt.Errorf("results_day requires duration > 0")
	}
	spikeFrac := cfg.SpikeFraction
	if spikeFrac <= 0 {
		spikeFrac = 0.2
	}
	if spikeFrac > 1 {
		return nil, fmt.Errorf("spike_fraction must be <= 1, got %v", spikeFrac)
	}
	spikeSec := cfg.SpikeSeconds
	if spikeSec <= 0 {
		spikeSec = 30
	}
	spikeDur := time.Duration(spikeSec * float64(time.Second))
	if spikeDur > cfg.Duration {
		spikeDur = cfg.Duration
	}

	spikeCount := int(math.Round(float64(cfg.Users) * spikeFrac))
	if spikeCount > cfg.Users {
		spikeCount = cfg.Users
	}
	tailCount := cfg.Users - spikeCount

	out := make([]time.Duration, 0, cfg.Users)
	for range spikeCount {
		d := time.Duration(rng.Float64() * float64(spikeDur))
		out = append(out, d)
	}

	tailDur := cfg.Duration - spikeDur
	if tailCount > 0 {
		if tailDur <= 0 {
			for range tailCount {
				out = append(out, time.Duration(rng.Float64()*float64(cfg.Duration)))
			}
		} else {
			// Truncated exponential decay over [spikeDur, duration) with scale tau = tailDur / 3.
			tau := float64(tailDur) / 3.0
			norm := 1.0 - math.Exp(-float64(tailDur)/tau)
			for range tailCount {
				u := rng.Float64() * norm
				dt := -tau * math.Log(1.0-u)
				d := spikeDur + time.Duration(dt)
				if d >= cfg.Duration {
					d = cfg.Duration - time.Nanosecond
				}
				out = append(out, d)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func genRamp(cfg ProfileConfig, rng *rand.Rand) ([]time.Duration, error) {
	if cfg.Duration <= 0 {
		return nil, fmt.Errorf("ramp requires duration > 0")
	}
	if cfg.PeakRate <= 0 {
		return nil, fmt.Errorf("ramp requires peak_rate > 0")
	}
	total := cfg.Users
	if total <= 0 {
		total = int(math.Round(0.5 * cfg.PeakRate * cfg.Duration.Seconds()))
	}
	if total <= 0 {
		total = 1
	}
	out := make([]time.Duration, total)
	durF := float64(cfg.Duration)
	for i := range total {
		// Inverse CDF for linear rate r(t) ~ t on [0, T]: t = T * sqrt(u).
		out[i] = time.Duration(durF * math.Sqrt(rng.Float64()))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func genSteady(cfg ProfileConfig, rng *rand.Rand) ([]time.Duration, error) {
	if cfg.Duration <= 0 {
		return nil, fmt.Errorf("steady requires duration > 0")
	}
	if cfg.Rate <= 0 {
		return nil, fmt.Errorf("steady requires rate > 0")
	}
	var out []time.Duration
	var t float64
	durSec := cfg.Duration.Seconds()
	for {
		dt := rng.ExpFloat64() / cfg.Rate
		t += dt
		if t >= durSec {
			break
		}
		out = append(out, time.Duration(t*float64(time.Second)))
	}
	return out, nil
}

func genPrequeue(cfg ProfileConfig, rng *rand.Rand) ([]time.Duration, error) {
	if cfg.BeforeUsers < 0 || cfg.AfterUsers < 0 || (cfg.BeforeUsers+cfg.AfterUsers) == 0 {
		return nil, fmt.Errorf("prequeue requires before_users + after_users > 0")
	}
	if cfg.BeforeSeconds <= 0 {
		return nil, fmt.Errorf("prequeue requires before_seconds > 0")
	}
	beforeDur := time.Duration(cfg.BeforeSeconds * float64(time.Second))
	afterDur := time.Duration(cfg.AfterSeconds * float64(time.Second))

	out := make([]time.Duration, 0, cfg.BeforeUsers+cfg.AfterUsers)
	for range cfg.BeforeUsers {
		out = append(out, time.Duration(rng.Float64()*float64(beforeDur)))
	}
	if cfg.AfterUsers > 0 {
		if afterDur <= 0 {
			return nil, fmt.Errorf("prequeue requires after_seconds > 0 when after_users > 0")
		}
		// Conditional on total count in [beforeDur, beforeDur+afterDur), Poisson arrivals are uniform.
		for range cfg.AfterUsers {
			out = append(out, beforeDur+time.Duration(rng.Float64()*float64(afterDur)))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}
