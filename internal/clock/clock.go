// Package clock provides an injectable time abstraction with real and fake implementations.
package clock

import (
	"container/heap"
	"sync"
	"time"
)

// Clock abstracts wall-clock time, timers, and tickers for deterministic testing.
type Clock interface {
	Now() time.Time
	Since(t time.Time) time.Duration
	Until(t time.Time) time.Duration
	Sleep(d time.Duration)
	After(d time.Duration) <-chan time.Time
	NewTimer(d time.Duration) Timer
	NewTicker(d time.Duration) Ticker
}

// Timer represents a single-shot timer.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

// Ticker represents a periodic ticker.
type Ticker interface {
	C() <-chan time.Time
	Stop()
	Reset(d time.Duration)
}

type realClock struct{}

// Real returns a Clock backed by the standard library time package.
func Real() Clock {
	return realClock{}
}

func (realClock) Now() time.Time                  { return time.Now() }
func (realClock) Since(t time.Time) time.Duration { return time.Since(t) }
func (realClock) Until(t time.Time) time.Duration { return time.Until(t) }
func (realClock) Sleep(d time.Duration)           { time.Sleep(d) }
func (realClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

func (realClock) NewTimer(d time.Duration) Timer {
	return &realTimer{t: time.NewTimer(d)}
}

func (realClock) NewTicker(d time.Duration) Ticker {
	return &realTicker{t: time.NewTicker(d)}
}

type realTimer struct{ t *time.Timer }

func (r *realTimer) C() <-chan time.Time        { return r.t.C }
func (r *realTimer) Stop() bool                 { return r.t.Stop() }
func (r *realTimer) Reset(d time.Duration) bool { return r.t.Reset(d) }

type realTicker struct{ t *time.Ticker }

func (r *realTicker) C() <-chan time.Time   { return r.t.C }
func (r *realTicker) Stop()                 { r.t.Stop() }
func (r *realTicker) Reset(d time.Duration) { r.t.Reset(d) }

type waiter struct {
	deadline time.Time
	period   time.Duration
	seq      uint64
	ch       chan time.Time
	active   bool
	index    int
}

type waiterHeap []*waiter

func (h waiterHeap) Len() int { return len(h) }
func (h waiterHeap) Less(i, j int) bool {
	if h[i].deadline.Equal(h[j].deadline) {
		return h[i].seq < h[j].seq
	}
	return h[i].deadline.Before(h[j].deadline)
}

func (h waiterHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}

func (h *waiterHeap) Push(x any) {
	w := x.(*waiter)
	w.index = len(*h)
	*h = append(*h, w)
}

func (h *waiterHeap) Pop() any {
	old := *h
	n := len(old)
	w := old[n-1]
	old[n-1] = nil
	w.index = -1
	*h = old[:n-1]
	return w
}

// Fake is a manually controlled Clock for deterministic unit and simulation tests.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	nextSeq uint64
	waiters waiterHeap
}

// NewFake returns a Fake clock initialized at start.
func NewFake(start time.Time) *Fake {
	return &Fake{now: start}
}

// Now returns the current fake time.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Since returns the fake time elapsed since t.
func (f *Fake) Since(t time.Time) time.Duration {
	return f.Now().Sub(t)
}

// Until returns the fake duration until t.
func (f *Fake) Until(t time.Time) time.Duration {
	return t.Sub(f.Now())
}

// Sleep blocks until the fake clock advances by d.
func (f *Fake) Sleep(d time.Duration) {
	if d <= 0 {
		return
	}
	<-f.After(d)
}

// After returns a channel that receives the fake time after duration d.
func (f *Fake) After(d time.Duration) <-chan time.Time {
	return f.NewTimer(d).C()
}

// NewTimer creates a fake single-shot timer that fires after d.
func (f *Fake) NewTimer(d time.Duration) Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := &waiter{
		deadline: f.now.Add(d),
		ch:       make(chan time.Time, 1),
		active:   true,
		index:    -1,
	}
	if d <= 0 {
		w.active = false
		w.ch <- f.now
		return &fakeTimer{f: f, w: w}
	}
	f.nextSeq++
	w.seq = f.nextSeq
	heap.Push(&f.waiters, w)
	return &fakeTimer{f: f, w: w}
}

// NewTicker creates a fake periodic ticker that fires every d.
func (f *Fake) NewTicker(d time.Duration) Ticker {
	if d <= 0 {
		panic("non-positive interval for NewTicker")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeq++
	w := &waiter{
		deadline: f.now.Add(d),
		period:   d,
		seq:      f.nextSeq,
		ch:       make(chan time.Time, 1),
		active:   true,
		index:    -1,
	}
	heap.Push(&f.waiters, w)
	return &fakeTicker{f: f, w: w}
}

// Advance moves the fake clock forward by d, firing all due timers and tickers in order.
func (f *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic("negative duration passed to Advance")
	}
	f.mu.Lock()
	target := f.now.Add(d)
	for len(f.waiters) > 0 {
		next := f.waiters[0]
		if next.deadline.After(target) {
			break
		}
		heap.Pop(&f.waiters)
		if !next.active {
			continue
		}
		f.now = next.deadline
		fireTime := f.now
		if next.period > 0 {
			next.deadline = next.deadline.Add(next.period)
			f.nextSeq++
			next.seq = f.nextSeq
			heap.Push(&f.waiters, next)
		} else {
			next.active = false
		}
		select {
		case next.ch <- fireTime:
		default:
		}
	}
	f.now = target
	f.mu.Unlock()
}

type fakeTimer struct {
	f *Fake
	w *waiter
}

func (t *fakeTimer) C() <-chan time.Time { return t.w.ch }

func (t *fakeTimer) Stop() bool {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	wasActive := t.w.active
	t.w.active = false
	if t.w.index >= 0 {
		heap.Remove(&t.f.waiters, t.w.index)
	}
	return wasActive
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	wasActive := t.w.active
	if t.w.index >= 0 {
		heap.Remove(&t.f.waiters, t.w.index)
	}
	select {
	case <-t.w.ch:
	default:
	}
	if d <= 0 {
		t.w.active = false
		t.w.ch <- t.f.now
		return wasActive
	}
	t.f.nextSeq++
	t.w.seq = t.f.nextSeq
	t.w.deadline = t.f.now.Add(d)
	t.w.active = true
	heap.Push(&t.f.waiters, t.w)
	return wasActive
}

type fakeTicker struct {
	f *Fake
	w *waiter
}

func (t *fakeTicker) C() <-chan time.Time { return t.w.ch }

func (t *fakeTicker) Stop() {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.w.active = false
	if t.w.index >= 0 {
		heap.Remove(&t.f.waiters, t.w.index)
	}
}

func (t *fakeTicker) Reset(d time.Duration) {
	if d <= 0 {
		panic("non-positive interval for Ticker.Reset")
	}
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.w.period = d
	if t.w.index >= 0 {
		heap.Remove(&t.f.waiters, t.w.index)
	}
	t.f.nextSeq++
	t.w.seq = t.f.nextSeq
	t.w.deadline = t.f.now.Add(d)
	t.w.active = true
	heap.Push(&t.f.waiters, t.w)
}
