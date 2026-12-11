package crowd

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"sync"
	"time"
	"turnstile/internal/clock"
)

// UserFn executes one user's session starting at actualStart for scheduledTime.
type UserFn func(ctx context.Context, idx int, scheduledTime, actualStart time.Time)

// RunSchedule launches each arrival in offsets according to an open arrival model,
// emits CROWD_T0=<unix_ms> on stdout, samples timeseries every second, and waits for all users.
func RunSchedule(ctx context.Context, clk clock.Clock, offsets []time.Duration, rec *Recorder, out io.Writer, fn UserFn) time.Time {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	t0 := clk.Now()
	if out != nil {
		_, _ = fmt.Fprintf(out, "CROWD_T0=%d\n", t0.UnixMilli())
	}

	stopTick := make(chan struct{})
	var tickWg sync.WaitGroup
	tickWg.Add(1)
	go func() {
		defer tickWg.Done()
		tk := clk.NewTicker(time.Second)
		defer tk.Stop()
		sec := 0
		for {
			select {
			case <-stopTick:
				return
			case <-tk.C():
				sec++
				row := rec.TickSecond(sec)
				if out != nil && sec%10 == 0 {
					_, _ = fmt.Fprintf(out, "t=%ds in_sys=%d wait=%d inside=%d app_ok=%d p99=%.1fms lag_max=%.1fms\n",
						sec, row.UsersInSystem, row.UsersWaiting, row.UsersInside, row.AppOK, row.AppP99Ms, rec.ResetMaxLagWindow())
				}
			}
		}
	}()

	var wg sync.WaitGroup
	var timer clock.Timer
	for i, off := range offsets {
		if ctx.Err() != nil {
			break
		}
		sched := t0.Add(off)
		now := clk.Now()
		if wait := sched.Sub(now); wait > 200*time.Microsecond {
			if timer == nil {
				timer = clk.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			select {
			case <-ctx.Done():
				timer.Stop()
				goto doneArrivals
			case <-timer.C():
			}
		}
		actual := clk.Now()
		rec.ObserveSchedLag(actual.Sub(sched))
		wg.Add(1)
		go func(idx int, st, act time.Time) {
			defer wg.Done()
			fn(ctx, idx, st, act)
		}(i, sched, actual)
	}

doneArrivals:
	if timer != nil {
		timer.Stop()
	}
	wg.Wait()
	close(stopTick)
	tickWg.Wait()
	return t0
}
