// Package gate implements adaptive concurrency limiters and the FIFO queueing gate.
package gate

import (
	"math"
	"sync"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
)

// Sample represents one completed upstream request observation.
type Sample struct {
	RTT      time.Duration
	Inflight int
	Dropped  bool
}

// Limiter dynamically computes the allowed upstream concurrency limit.
type Limiter interface {
	Limit() int
	Observe(s Sample)
}

// Fixed is a static concurrency limiter.
type Fixed struct {
	limit int
}

// NewFixed returns a Fixed limiter with limit (>= 1).
func NewFixed(limit int) *Fixed {
	if limit < 1 {
		limit = 1
	}
	return &Fixed{limit: limit}
}

// Limit returns the fixed concurrency limit.
func (f *Fixed) Limit() int { return f.limit }

// Observe is a no-op for the fixed limiter.
func (f *Fixed) Observe(Sample) {}

// AIMD implements additive-increase multiplicative-decrease concurrency control.
type AIMD struct {
	mu      sync.Mutex
	limit   float64
	min     float64
	max     float64
	backoff float64
}

// NewAIMD creates an AIMD limiter from config.
func NewAIMD(cfg config.AIMDConfig) *AIMD {
	return &AIMD{
		limit:   float64(cfg.Initial),
		min:     float64(cfg.Min),
		max:     float64(cfg.Max),
		backoff: cfg.Backoff,
	}
}

// Limit returns floor(limit) clamped to [min, max].
func (a *AIMD) Limit() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	v := int(math.Floor(a.limit))
	if v < int(a.min) {
		return int(a.min)
	}
	return v
}

// Observe adjusts the concurrency limit based on drop status and utilization.
func (a *AIMD) Observe(s Sample) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.Dropped {
		a.limit = math.Max(a.min, a.limit*a.backoff)
		return
	}
	if float64(s.Inflight) >= a.limit/2.0 {
		a.limit = math.Min(a.max, a.limit+1.0/a.limit)
	}
}

// Gradient2 implements the windowed Gradient2 adaptive concurrency limiter (§6.3).
type Gradient2 struct {
	mu        sync.Mutex
	clk       clock.Clock
	limit     float64
	min       float64
	max       float64
	tolerance float64
	smoothing float64
	alpha     float64

	windowStart time.Time
	sumRTT      float64
	count       int
	drops       int
	maxInflight int

	windowCount int
	longRTT     float64
}

// NewGradient2 creates a Gradient2 limiter driven by clk and cfg.
func NewGradient2(clk clock.Clock, cfg config.Gradient2Config) *Gradient2 {
	if clk == nil {
		clk = clock.Real()
	}
	lw := cfg.LongWindow
	if lw < 1 {
		lw = 600
	}
	return &Gradient2{
		clk:         clk,
		limit:       float64(cfg.Initial),
		min:         float64(cfg.Min),
		max:         float64(cfg.Max),
		tolerance:   cfg.Tolerance,
		smoothing:   cfg.Smoothing,
		alpha:       2.0 / float64(lw+1),
		windowStart: clk.Now(),
	}
}

// Limit returns floor(limit) clamped to >= min.
func (g *Gradient2) Limit() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	v := int(math.Floor(g.limit))
	if v < int(g.min) {
		return int(g.min)
	}
	return v
}

// Observe accumulates RTT samples into windows and updates the concurrency limit when a window closes.
func (g *Gradient2) Observe(s Sample) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.clk.Now()
	rttSec := s.RTT.Seconds()
	if rttSec < 1e-6 {
		rttSec = 1e-6
	}
	g.sumRTT += rttSec
	g.count++
	if s.Dropped {
		g.drops++
	}
	if s.Inflight > g.maxInflight {
		g.maxInflight = s.Inflight
	}

	age := now.Sub(g.windowStart)
	ready := (age >= 100*time.Millisecond && g.count >= 10) || (age >= time.Second && g.count >= 1)
	if !ready {
		return
	}

	short := g.sumRTT / float64(g.count)
	maxInfl := g.maxInflight
	dropFrac := float64(g.drops) / float64(g.count)

	// Reset window accumulators.
	g.windowStart = now
	g.sumRTT = 0
	g.count = 0
	g.drops = 0
	g.maxInflight = 0

	g.windowCount++
	if g.windowCount <= 10 {
		g.longRTT = g.longRTT + (short-g.longRTT)/float64(g.windowCount)
	} else {
		g.longRTT = g.alpha*short + (1.0-g.alpha)*g.longRTT
	}

	if dropFrac > 0.01 {
		g.limit = math.Max(g.min, g.limit*0.8)
		return
	}
	if float64(maxInfl) < g.limit/2.0 {
		return
	}
	if g.longRTT/short > 2.0 {
		g.longRTT *= 0.95
	}

	gradient := g.tolerance * g.longRTT / short
	if gradient < 0.5 {
		gradient = 0.5
	} else if gradient > 1.0 {
		gradient = 1.0
	}

	target := g.limit*gradient + math.Sqrt(g.limit)
	next := g.limit*(1.0-g.smoothing) + target*g.smoothing
	if next < g.min {
		next = g.min
	} else if next > g.max {
		next = g.max
	}
	g.limit = next
}

// NewLimiter constructs the configured Limiter algorithm.
func NewLimiter(clk clock.Clock, cfg config.GateConfig) Limiter {
	switch cfg.Algorithm {
	case "fixed":
		return NewFixed(cfg.Fixed.Limit)
	case "aimd":
		return NewAIMD(cfg.AIMD)
	default:
		return NewGradient2(clk, cfg.Gradient2)
	}
}
