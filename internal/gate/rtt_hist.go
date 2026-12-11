package gate

import (
	"sync"
	"time"
	"turnstile/internal/clock"
)

const (
	ringBuckets = 10
	bucketWidth = 100 * time.Millisecond
)

// Fixed log-spaced upper bounds in milliseconds (from 1ms up to 30,000ms).
var histBoundsMs = []float64{
	1, 2, 4, 8, 12, 16, 25, 35, 50, 75, 100, 150, 200, 250, 300, 400, 500, 750,
	1000, 1500, 2000, 3000, 5000, 10000, 15000, 20000, 30000,
}

type histBucket struct {
	secDecile int64
	counts    [28]uint64 // len(histBoundsMs) + 1 overflow bin
}

// RTTHistogram tracks a sliding 1-second RTT distribution using 10 x 100ms ring buckets (D6).
type RTTHistogram struct {
	mu      sync.Mutex
	clk     clock.Clock
	buckets [ringBuckets]histBucket
}

// NewRTTHistogram constructs a sliding 1-second RTT histogram using clk.
func NewRTTHistogram(clk clock.Clock) *RTTHistogram {
	if clk == nil {
		clk = clock.Real()
	}
	return &RTTHistogram{clk: clk}
}

// Observe records one upstream RTT observation.
func (h *RTTHistogram) Observe(rtt time.Duration) {
	ms := float64(rtt.Microseconds()) / 1000.0
	bin := len(histBoundsMs)
	for i, bound := range histBoundsMs {
		if ms <= bound {
			bin = i
			break
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	decile := h.clk.Now().UnixMilli() / bucketWidth.Milliseconds()
	slot := int(decile % ringBuckets)
	if slot < 0 {
		slot += ringBuckets
	}
	if h.buckets[slot].secDecile != decile {
		h.buckets[slot] = histBucket{secDecile: decile}
	}
	h.buckets[slot].counts[bin]++
}

// P95Ms returns the estimated 95th percentile RTT in milliseconds over the last 1 second.
func (h *RTTHistogram) P95Ms() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()

	curDecile := h.clk.Now().UnixMilli() / bucketWidth.Milliseconds()
	minDecile := curDecile - (ringBuckets - 1)

	var merged [28]uint64
	var total uint64
	for i := range ringBuckets {
		b := &h.buckets[i]
		if b.secDecile < minDecile || b.secDecile > curDecile {
			continue
		}
		for j, c := range b.counts {
			merged[j] += c
			total += c
		}
	}
	if total == 0 {
		return 0
	}

	target := uint64(0.95*float64(total) + 0.999999)
	if target < 1 {
		target = 1
	}
	var cum uint64
	for i, c := range merged {
		cum += c
		if cum >= target {
			if i < len(histBoundsMs) {
				return histBoundsMs[i]
			}
			return histBoundsMs[len(histBoundsMs)-1]
		}
	}
	return 0
}
