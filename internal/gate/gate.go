package gate

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/metrics"
)

// ErrShed indicates the gate rejected a request due to queue full or queue timeout.
var ErrShed = errors.New("gate shed")

type waiter struct {
	ch      chan struct{}
	granted bool
	elem    *list.Element
}

// Snapshot captures instantaneous gate state for metrics, node stats, and admin API.
type Snapshot struct {
	Limit    int
	Inflight int
	Waiters  int
}

// Gate bounds inflight upstream requests using a Limiter and a FIFO waiter queue.
type Gate struct {
	mu           sync.Mutex
	limiter      Limiter
	clk          clock.Clock
	queueTimeout time.Duration
	metrics      *metrics.Metrics

	inflight int
	waiters  *list.List

	// StrictRelease causes double calls to release() to panic (enabled in tests).
	StrictRelease bool
}

// New constructs a Gate with the given limiter, clock, queue timeout, and optional metrics.
func New(limiter Limiter, clk clock.Clock, queueTimeout time.Duration, m *metrics.Metrics) *Gate {
	if clk == nil {
		clk = clock.Real()
	}
	if queueTimeout <= 0 {
		queueTimeout = 2 * time.Second
	}
	g := &Gate{
		limiter:      limiter,
		clk:          clk,
		queueTimeout: queueTimeout,
		metrics:      m,
		waiters:      list.New(),
	}
	if m != nil {
		m.GateLimit.Set(float64(limiter.Limit()))
	}
	return g
}

// Snapshot returns the current limit, inflight count, and queued waiter count.
func (g *Gate) Snapshot() Snapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	return Snapshot{
		Limit:    g.limiter.Limit(),
		Inflight: g.inflight,
		Waiters:  g.waiters.Len(),
	}
}

// Acquire waits for a concurrency slot until granted, queue timeout, queue full, or ctx cancellation.
// On success, the caller must invoke release exactly once with the upstream RTT and drop classification.
func (g *Gate) Acquire(ctx context.Context) (func(rtt time.Duration, dropped bool), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	g.mu.Lock()
	limit := g.limiter.Limit()
	if g.inflight < limit && g.waiters.Len() == 0 {
		g.inflight++
		inflightAtStart := g.inflight
		g.updateGaugesLocked(limit)
		g.mu.Unlock()
		return g.makeRelease(inflightAtStart), nil
	}

	maxWaiters := max(limit*2, 50)
	if g.waiters.Len() >= maxWaiters {
		if g.metrics != nil {
			g.metrics.GateShedsTotal.Inc()
		}
		g.mu.Unlock()
		return nil, ErrShed
	}

	w := &waiter{ch: make(chan struct{})}
	w.elem = g.waiters.PushBack(w)
	g.updateGaugesLocked(limit)
	g.mu.Unlock()

	timer := g.clk.NewTimer(g.queueTimeout)
	defer timer.Stop()

	select {
	case <-w.ch:
		return g.makeRelease(g.currentInflight()), nil
	case <-timer.C():
		g.mu.Lock()
		if w.granted {
			infl := g.inflight
			g.mu.Unlock()
			return g.makeRelease(infl), nil
		}
		g.waiters.Remove(w.elem)
		if g.metrics != nil {
			g.metrics.GateShedsTotal.Inc()
		}
		g.updateGaugesLocked(g.limiter.Limit())
		g.mu.Unlock()
		return nil, ErrShed
	case <-ctx.Done():
		g.mu.Lock()
		if w.granted {
			g.mu.Unlock()
			g.releaseInternal(0, false, g.currentInflight())
			return nil, ctx.Err()
		}
		g.waiters.Remove(w.elem)
		g.updateGaugesLocked(g.limiter.Limit())
		g.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (g *Gate) currentInflight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inflight
}

func (g *Gate) makeRelease(inflightAtStart int) func(time.Duration, bool) {
	var once atomic.Bool
	return func(rtt time.Duration, dropped bool) {
		if !once.CompareAndSwap(false, true) {
			if g.StrictRelease {
				panic("gate: release called more than once")
			}
			return
		}
		g.releaseInternal(rtt, dropped, inflightAtStart)
	}
}

func (g *Gate) releaseInternal(rtt time.Duration, dropped bool, inflightAtStart int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if rtt > 0 || dropped {
		g.limiter.Observe(Sample{
			RTT:      rtt,
			Inflight: inflightAtStart,
			Dropped:  dropped,
		})
	}
	if dropped && g.metrics != nil {
		g.metrics.GateDropsTotal.Inc()
	}

	g.inflight--
	if g.inflight < 0 {
		g.inflight = 0
	}

	limit := g.limiter.Limit()
	for g.inflight < limit && g.waiters.Len() > 0 {
		front := g.waiters.Front()
		w := front.Value.(*waiter)
		g.waiters.Remove(front)
		w.granted = true
		g.inflight++
		close(w.ch)
	}
	g.updateGaugesLocked(limit)
}

func (g *Gate) updateGaugesLocked(limit int) {
	if g.metrics == nil {
		return
	}
	g.metrics.GateLimit.Set(float64(limit))
	g.metrics.GateInflight.Set(float64(g.inflight))
	g.metrics.GateWaiters.Set(float64(g.waiters.Len()))
}
