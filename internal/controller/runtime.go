package controller

import (
	"context"
	"errors"
	"sync"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/queue"
)

// StatsSource provides per-second request/shed/drop/pass/join deltas and RTT p95 from the proxy/room.
type StatsSource interface {
	DrainNodeStats() queue.NodeStats
}

// Runtime manages background state refresh, node stats publishing, HLL active-user flushing,
// and leader-elected admission controller execution.
type Runtime struct {
	cfg     config.Config
	store   queue.Store
	clk     clock.Clock
	ctrl    *Controller
	gate    *gate.Gate
	hist    *gate.RTTHistogram
	src     StatsSource
	metrics *metrics.Metrics

	stateMu     sync.RWMutex
	localState  queue.State
	lastRefresh time.Time
	degraded    bool

	leaderMu sync.RWMutex
	isLeader bool
	lease    queue.Lease

	activeMu  sync.Mutex
	activeBuf []string
}

// NewRuntime constructs a Runtime for one Turnstile node.
func NewRuntime(cfg config.Config, store queue.Store, clk clock.Clock, g *gate.Gate, hist *gate.RTTHistogram, src StatsSource, m *metrics.Metrics) *Runtime {
	if clk == nil {
		clk = clock.Real()
	}
	return &Runtime{
		cfg:     cfg,
		store:   store,
		clk:     clk,
		ctrl:    New(cfg, store, clk, m),
		gate:    g,
		hist:    hist,
		src:     src,
		metrics: m,
		localState: queue.State{
			Mode:          cfg.Mode,
			RedeemRatio:   1.0,
			PrequeuePhase: "none",
		},
		lastRefresh: clk.Now(),
	}
}

// LocalState returns the cached cluster state, whether Redis is degraded, and last refresh time.
func (r *Runtime) LocalState() (st queue.State, degraded bool, lastRefresh time.Time) {
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return r.localState, r.degraded, r.lastRefresh
}

// IsLeader returns true if this node currently holds the active leader lease.
func (r *Runtime) IsLeader() bool {
	r.leaderMu.RLock()
	defer r.leaderMu.RUnlock()
	return r.isLeader
}

// RecordActive queues a pass-holder's sid to be flushed to the Redis HLL.
func (r *Runtime) RecordActive(sid string) {
	if sid == "" {
		return
	}
	r.activeMu.Lock()
	if len(r.activeBuf) < 20000 {
		r.activeBuf = append(r.activeBuf, sid)
	}
	r.activeMu.Unlock()
}

// RefreshNow triggers an immediate read of cluster state from Redis.
func (r *Runtime) RefreshNow(ctx context.Context) {
	r.refreshOnce(ctx)
}

// Run starts the state refresh, stats publishing, HLL flush, and leadership loops until ctx cancels.
func (r *Runtime) Run(ctx context.Context) {
	// Perform an initial state refresh immediately.
	r.refreshOnce(ctx)

	var wg sync.WaitGroup
	wg.Add(3)

	// 1. Local state refresh every 250ms.
	go func() {
		defer wg.Done()
		tk := r.clk.NewTicker(250 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C():
				r.refreshOnce(ctx)
			}
		}
	}()

	// 2. Node stats + HLL active-user flush every 1s.
	go func() {
		defer wg.Done()
		tk := r.clk.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C():
				r.publishStatsOnce(ctx)
				r.flushActiveOnce(ctx)
			}
		}
	}()

	// 3. Leadership election & admission controller loop every 1s.
	go func() {
		defer wg.Done()
		tk := r.clk.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				r.releaseIfLeader()
				return
			case <-tk.C():
				r.leaderTick(ctx)
			}
		}
	}()

	wg.Wait()
}

func (r *Runtime) refreshOnce(ctx context.Context) {
	rCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	st, err := r.store.ReadState(rCtx)
	if err != nil {
		r.stateMu.Lock()
		r.degraded = true
		age := r.clk.Since(r.lastRefresh).Seconds()
		r.stateMu.Unlock()
		if r.metrics != nil {
			r.metrics.StateRefreshAgeSecond.Set(age)
		}
		return
	}

	r.stateMu.Lock()
	r.localState = st
	r.degraded = false
	r.lastRefresh = r.clk.Now()
	r.stateMu.Unlock()

	if r.metrics != nil {
		r.metrics.StateRefreshAgeSecond.Set(0)
		if st.RoomActive {
			r.metrics.RoomActive.Set(1)
		} else {
			r.metrics.RoomActive.Set(0)
		}
		r.metrics.RoomSeq.Set(float64(st.Seq))
		r.metrics.RoomServedUpto.Set(float64(st.ServedUpto))
		r.metrics.RoomWaiting.Set(float64(max(0, st.Seq-st.ServedUpto)))
		r.metrics.RoomAdmitRate.Set(st.AdmitRate)
		r.metrics.RoomTicketsPerSec.Set(st.TicketsPerSec)
		r.metrics.RoomRedeemRatio.Set(st.RedeemRatio)
	}
}

func (r *Runtime) publishStatsOnce(ctx context.Context) {
	var ns queue.NodeStats
	if r.src != nil {
		ns = r.src.DrainNodeStats()
	}
	snap := r.gate.Snapshot()
	ns.NodeID = r.cfg.NodeID
	ns.InflightAvg = float64(snap.Inflight)
	ns.Limit = snap.Limit
	if r.hist != nil {
		ns.P95Ms = r.hist.P95Ms()
	}
	pCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_ = r.store.PublishNodeStats(pCtx, r.cfg.NodeID, ns)
}

func (r *Runtime) flushActiveOnce(ctx context.Context) {
	r.activeMu.Lock()
	if len(r.activeBuf) == 0 {
		r.activeMu.Unlock()
		return
	}
	batch := r.activeBuf
	r.activeBuf = nil
	r.activeMu.Unlock()

	fCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_ = r.store.AddActive(fCtx, batch)

	if r.metrics != nil {
		if cnt, err := r.store.ActiveCount(fCtx); err == nil {
			r.metrics.RoomActiveUsers.Set(float64(cnt))
		}
	}
}

func (r *Runtime) leaderTick(ctx context.Context) {
	tCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()

	r.leaderMu.RLock()
	held := r.isLeader
	lease := r.lease
	r.leaderMu.RUnlock()

	if !held {
		newLease, won, err := r.store.AcquireLeader(tCtx, r.cfg.NodeID)
		if err != nil || !won {
			return
		}
		st, _ := r.store.ReadState(tCtx)
		r.ctrl.ResetLocal(st)
		r.setLeader(true, newLease)
		lease = newLease
	} else {
		renewed, err := r.store.RenewLeader(tCtx, lease)
		if err != nil || !renewed {
			r.setLeader(false, queue.Lease{})
			return
		}
	}

	if err := r.ctrl.Tick(tCtx, lease); err != nil {
		if errors.Is(err, queue.ErrNotLeader) {
			r.setLeader(false, queue.Lease{})
		}
	}
}

func (r *Runtime) setLeader(held bool, lease queue.Lease) {
	r.leaderMu.Lock()
	changed := r.isLeader != held
	r.isLeader = held
	r.lease = lease
	r.leaderMu.Unlock()

	if r.metrics != nil {
		if held {
			r.metrics.Leader.Set(1)
		} else {
			r.metrics.Leader.Set(0)
		}
		if changed {
			r.metrics.LeaderChangesTotal.Inc()
		}
	}
}

func (r *Runtime) releaseIfLeader() {
	r.leaderMu.RLock()
	held := r.isLeader
	lease := r.lease
	r.leaderMu.RUnlock()
	if !held {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = r.store.ReleaseLeader(ctx, lease)
	r.setLeader(false, queue.Lease{})
}
