package gate

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
)

func TestFixedAndAIMDLimiters(t *testing.T) {
	f := NewFixed(42)
	if f.Limit() != 42 {
		t.Fatalf("Fixed.Limit() = %d, want 42", f.Limit())
	}
	f.Observe(Sample{RTT: time.Second, Inflight: 42, Dropped: true})
	if f.Limit() != 42 {
		t.Fatal("Fixed limit should not change")
	}

	a := NewAIMD(config.AIMDConfig{Initial: 20, Min: 5, Max: 100, Backoff: 0.9})
	// Below half inflight: no increase.
	for range 25 {
		a.Observe(Sample{RTT: 10 * time.Millisecond, Inflight: 5})
	}
	if a.Limit() != 20 {
		t.Fatalf("expected app-limited AIMD to hold at 20, got %d", a.Limit())
	}
	// Above half inflight: additive increase (~ +1 per window of 20; 21 samples clears float64 rounding).
	for range 21 {
		a.Observe(Sample{RTT: 10 * time.Millisecond, Inflight: 15})
	}
	if a.Limit() != 21 {
		t.Fatalf("expected AIMD increase to 21, got %d", a.Limit())
	}
	// Drop backs off by 0.9.
	a.Observe(Sample{RTT: 10 * time.Millisecond, Inflight: 15, Dropped: true})
	if a.Limit() != 18 {
		t.Fatalf("expected AIMD backoff to 18, got %d", a.Limit())
	}
	// Clamped at min.
	for range 50 {
		a.Observe(Sample{Dropped: true})
	}
	if a.Limit() != 5 {
		t.Fatalf("expected AIMD floor at 5, got %d", a.Limit())
	}
}

func TestGradient2LimiterScenarios(t *testing.T) {
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fc := clock.NewFake(start)
	cfg := config.Gradient2Config{
		Initial:    20,
		Min:        5,
		Max:        100,
		Tolerance:  1.5,
		Smoothing:  0.2,
		LongWindow: 600,
	}
	g := NewGradient2(fc, cfg)

	closeWindow := func(rtt time.Duration, inflight int, dropped bool) {
		fc.Advance(110 * time.Millisecond)
		for range 10 {
			g.Observe(Sample{RTT: rtt, Inflight: inflight, Dropped: dropped})
		}
	}

	// Warm-up 10 windows at steady 20ms, inflight >= limit/2: limit grows via +sqrt(limit).
	for range 12 {
		closeWindow(20*time.Millisecond, g.Limit(), false)
	}
	grown := g.Limit()
	if grown <= 20 {
		t.Fatalf("expected steady-state limit growth above 20, got %d", grown)
	}

	// App-limited skip: inflight < limit/2 holds limit steady even with higher RTT.
	beforeSkip := g.Limit()
	for range 5 {
		closeWindow(200*time.Millisecond, 1, false)
	}
	if g.Limit() != beforeSkip {
		t.Fatalf("expected app-limited skip to preserve limit %d, got %d", beforeSkip, g.Limit())
	}

	// Latency jump (5x) pushes limit down toward min.
	for range 20 {
		closeWindow(500*time.Millisecond, g.Limit(), false)
	}
	if g.Limit() >= beforeSkip {
		t.Fatalf("expected limit drop after latency increase, got %d >= %d", g.Limit(), beforeSkip)
	}

	// Drops reduce limit by 0.8 per window down to min.
	for range 15 {
		closeWindow(20*time.Millisecond, g.Limit(), true)
	}
	if g.Limit() != 5 {
		t.Fatalf("expected clamp to min 5 after drops, got %d", g.Limit())
	}
}

func TestGateFIFOOrderTimeoutAndCancel(t *testing.T) {
	fc := clock.NewFake(time.Unix(1000, 0))
	g := New(NewFixed(1), fc, 500*time.Millisecond, nil)
	g.StrictRelease = true

	rel1, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	// Enqueue two waiters in FIFO order.
	order := make(chan int, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r, err := g.Acquire(context.Background())
		if err != nil {
			t.Errorf("waiter 1 err: %v", err)
			return
		}
		order <- 1
		r(10*time.Millisecond, false)
	}()
	time.Sleep(10 * time.Millisecond)
	go func() {
		defer wg.Done()
		r, err := g.Acquire(context.Background())
		if err != nil {
			t.Errorf("waiter 2 err: %v", err)
			return
		}
		order <- 2
		r(10*time.Millisecond, false)
	}()
	// Wait until both waiters are queued.
	for g.Snapshot().Waiters < 2 {
		time.Sleep(time.Millisecond)
	}

	rel1(10*time.Millisecond, false)
	wg.Wait()
	close(order)
	if <-order != 1 || <-order != 2 {
		t.Fatal("expected FIFO waiter wakeups 1 then 2")
	}

	// Double release must panic when StrictRelease=true.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on double release")
			}
		}()
		rel1(10*time.Millisecond, false)
	}()

	// Queue timeout sheds with ErrShed.
	relHold, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	shedCh := make(chan error, 1)
	go func() {
		_, err := g.Acquire(context.Background())
		shedCh <- err
	}()
	for g.Snapshot().Waiters < 1 {
		time.Sleep(time.Millisecond)
	}
	fc.Advance(600 * time.Millisecond)
	if err := <-shedCh; !errors.Is(err, ErrShed) {
		t.Fatalf("expected ErrShed on timeout, got %v", err)
	}

	// Context cancel removes waiter.
	ctx, cancel := context.WithCancel(context.Background())
	cancelCh := make(chan error, 1)
	go func() {
		_, err := g.Acquire(ctx)
		cancelCh <- err
	}()
	for g.Snapshot().Waiters < 1 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-cancelCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	relHold(5*time.Millisecond, false)
}

func TestRTTHistogramSlidingWindow(t *testing.T) {
	fc := clock.NewFake(time.Unix(100, 0))
	h := NewRTTHistogram(fc)
	for range 95 {
		h.Observe(10 * time.Millisecond)
	}
	for range 5 {
		h.Observe(200 * time.Millisecond)
	}
	if p95 := h.P95Ms(); p95 < 10 || p95 > 200 {
		t.Fatalf("unexpected p95 %v", p95)
	}
	fc.Advance(1100 * time.Millisecond)
	if p95 := h.P95Ms(); p95 != 0 {
		t.Fatalf("expected expired window p95=0, got %v", p95)
	}
}
