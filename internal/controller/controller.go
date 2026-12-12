// Package controller implements Turnstile's leader-elected admission controller and pre-queue lottery.
package controller

import (
	"context"
	"crypto/rand"
	"math"
	"math/big"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/metrics"
	"turnstile/internal/queue"
)

// Controller executes the 1-second admission control tick on the active leader.
type Controller struct {
	cfg     config.Config
	store   queue.Store
	clk     clock.Clock
	metrics *metrics.Metrics

	// Stateful controller history across ticks (reset on leadership acquisition).
	admitRate       float64
	carry           float64
	activateTicks   int
	calmTicks       int
	newPassHistory  []int64
	prevSeq         int64
	prevServedUpto  int64
	prevTickTime    time.Time
	cooldownUntil   time.Time
	incCooldown     time.Time
	ticketsPerSec   float64
	joinRate        float64
	initializedRate bool
}

// New constructs a Controller.
func New(cfg config.Config, store queue.Store, clk clock.Clock, m *metrics.Metrics) *Controller {
	if clk == nil {
		clk = clock.Real()
	}
	return &Controller{
		cfg:       cfg,
		store:     store,
		clk:       clk,
		metrics:   m,
		admitRate: cfg.Room.Rate.Initial,
	}
}

// ResetLocal resets per-leader smoothing history when acquiring leadership.
func (c *Controller) ResetLocal(st queue.State) {
	c.activateTicks = 0
	c.calmTicks = 0
	c.carry = 0
	c.newPassHistory = nil
	c.prevSeq = st.Seq
	c.prevServedUpto = st.ServedUpto
	c.prevTickTime = c.clk.Now()
	c.cooldownUntil = time.Time{}
	c.incCooldown = time.Time{}
	c.ticketsPerSec = st.TicketsPerSec
	c.joinRate = st.JoinRate
	if st.AdmitRate > 0 {
		c.admitRate = st.AdmitRate
		c.initializedRate = true
	} else {
		c.admitRate = c.cfg.Room.Rate.Initial
		c.initializedRate = false
	}
}

// Tick runs one admission control cycle under the given leader lease.
func (c *Controller) Tick(ctx context.Context, lease queue.Lease) error {
	now := c.clk.Now()
	dt := now.Sub(c.prevTickTime).Seconds()
	if dt <= 0 || dt > 10 {
		dt = 1.0
	}
	c.prevTickTime = now

	st, err := c.store.ReadState(ctx)
	if err != nil {
		return err
	}

	// Handle pre-queue opening lottery if opens_at is configured.
	if !c.cfg.OpensAtTime.IsZero() {
		if now.Before(c.cfg.OpensAtTime) {
			return c.writePrequeueHold(ctx, lease, st, now, dt)
		}
		if st.PrequeuePhase == "open" || st.PrequeuePhase == "assigning" {
			if err := c.runPrequeueAssignment(ctx, lease); err != nil {
				return err
			}
			st, err = c.store.ReadState(ctx)
			if err != nil {
				return err
			}
		}
	}

	stats, err := c.store.ReadNodeStats(ctx, 3*time.Second)
	if err != nil {
		return err
	}

	var sumInflight, sumLimit float64
	var sumReqs, sumSheds, sumDrops, sumNewPasses int64
	var maxP95 float64
	for _, ns := range stats {
		sumInflight += ns.InflightAvg
		sumLimit += float64(ns.Limit)
		sumReqs += ns.Requests
		sumSheds += ns.Sheds
		sumDrops += ns.Drops
		sumNewPasses += ns.NewPasses
		if ns.P95Ms > maxP95 {
			maxP95 = ns.P95Ms
		}
	}

	c.newPassHistory = append(c.newPassHistory, sumNewPasses)
	if len(c.newPassHistory) > 10 {
		c.newPassHistory = c.newPassHistory[len(c.newPassHistory)-10:]
	}

	var util float64
	if sumLimit > 0 {
		util = sumInflight / sumLimit
	}
	denom := float64(max(1, sumReqs))
	shedRatio := float64(sumSheds) / denom
	dropRatio := float64(sumDrops) / denom
	sloMs := float64(c.cfg.Room.SLOP95.Microseconds()) / 1000.0
	waiting := max(0, st.Seq-st.ServedUpto)

	rateMin := c.cfg.Room.Rate.Min
	rateMax := c.cfg.Room.Rate.Max
	if st.RateMin > 0 {
		rateMin = st.RateMin
	}
	if st.RateMax > 0 {
		rateMax = st.RateMax
	}
	if rateMax < rateMin {
		rateMax = rateMin
	}

	mode := st.Mode
	if mode == "" {
		mode = c.cfg.Mode
	}

	roomActive := st.RoomActive
	switch mode {
	case "off", "limiter":
		roomActive = false
		c.activateTicks = 0
		c.calmTicks = 0
	case "always":
		if !roomActive {
			roomActive = true
			if !c.initializedRate {
				c.admitRate = clampFloat(c.cfg.Room.Rate.Initial, rateMin, rateMax)
				c.initializedRate = true
			}
		}
	default: // auto
		if !roomActive {
			if shedRatio > c.cfg.Room.Activate.ShedRatio || maxP95 > sloMs {
				c.activateTicks++
			} else {
				c.activateTicks = 0
			}
			if c.activateTicks >= c.cfg.Room.Activate.Ticks {
				roomActive = true
				c.activateTicks = 0
				c.calmTicks = 0
				meanPasses := meanInt64(c.newPassHistory)
				initRate := 0.5 * meanPasses
				if initRate < rateMin {
					initRate = max(rateMin, c.cfg.Room.Rate.Initial)
				}
				c.admitRate = clampFloat(initRate, rateMin, rateMax)
				c.initializedRate = true
			}
		} else {
			if waiting == 0 && util < c.cfg.Room.Deactivate.UtilBelow && shedRatio == 0 {
				c.calmTicks++
			} else {
				c.calmTicks = 0
			}
			if c.calmTicks >= c.cfg.Room.Deactivate.CalmSeconds {
				roomActive = false
				c.calmTicks = 0
			}
		}
	}

	redeemRatio := c.computeRedeemRatio(ctx, st, now)

	var nRelease int64
	if roomActive {
		overloaded := shedRatio > 0.005 || dropRatio > 0.005 || maxP95 > sloMs
		headroom := !overloaded && util < 0.65 && maxP95 < 0.4*sloMs

		if overloaded {
			if !now.Before(c.cooldownUntil) {
				c.admitRate = math.Max(rateMin, c.admitRate*c.cfg.Room.Rate.DecreaseFactor)
				c.cooldownUntil = now.Add(4 * time.Second)
				c.incCooldown = now.Add(4 * time.Second)
			}
		} else if headroom && waiting > 0 && !now.Before(c.cooldownUntil) && !now.Before(c.incCooldown) {
			inc := math.Max(c.cfg.Room.Rate.IncreaseMin, c.admitRate*(c.cfg.Room.Rate.IncreasePct/100.0))
			c.admitRate = math.Min(rateMax, c.admitRate+inc)
			c.incCooldown = now.Add(3 * time.Second)
		}
		c.admitRate = clampFloat(c.admitRate, rateMin, rateMax)

		capped := false
		if st.Paused {
			capped = true
		} else if c.cfg.Room.MaxActiveUsers > 0 {
			active, err := c.store.ActiveCount(ctx)
			if err == nil && active >= int64(c.cfg.Room.MaxActiveUsers) {
				capped = true
			}
		}

		if !capped && waiting > 0 {
			users := c.admitRate*dt + c.carry
			nUsers := math.Floor(users)
			c.carry = users - nUsers
			nRelease = int64(math.Ceil(nUsers / clampFloat(redeemRatio, 0.33, 1.0)))
			if nRelease > waiting {
				nRelease = waiting
			}
		}
	}

	newServed, err := c.store.Advance(ctx, lease, nRelease)
	if err != nil {
		return err
	}

	deltaServed := float64(max(0, newServed-c.prevServedUpto)) / dt
	c.prevServedUpto = newServed
	alpha30 := 1.0 - math.Exp(-math.Ln2*dt/30.0)
	c.ticketsPerSec = alpha30*deltaServed + (1.0-alpha30)*c.ticketsPerSec

	deltaSeq := float64(max(0, st.Seq-c.prevSeq)) / dt
	c.prevSeq = st.Seq
	alpha10 := 1.0 - math.Exp(-math.Ln2*dt/10.0)
	c.joinRate = alpha10*deltaSeq + (1.0-alpha10)*c.joinRate

	err = c.store.WriteControl(ctx, lease, queue.ControlFields{
		RoomActive:    roomActive,
		AdmitRate:     c.admitRate,
		TicketsPerSec: c.ticketsPerSec,
		RedeemRatio:   redeemRatio,
		JoinRate:      c.joinRate,
	})
	if err != nil {
		return err
	}

	c.updateMetrics(roomActive, st.Seq, newServed, redeemRatio)
	return nil
}

func (c *Controller) writePrequeueHold(ctx context.Context, lease queue.Lease, st queue.State, _ time.Time, dt float64) error {
	if _, err := c.store.Advance(ctx, lease, 0); err != nil {
		return err
	}
	deltaSeq := float64(max(0, st.Seq-c.prevSeq)) / dt
	c.prevSeq = st.Seq
	alpha10 := 1.0 - math.Exp(-math.Ln2*dt/10.0)
	c.joinRate = alpha10*deltaSeq + (1.0-alpha10)*c.joinRate
	if err := c.store.WriteControl(ctx, lease, queue.ControlFields{
		RoomActive:    true,
		AdmitRate:     0,
		TicketsPerSec: 0,
		RedeemRatio:   1.0,
		JoinRate:      c.joinRate,
	}); err != nil {
		return err
	}
	c.updateMetrics(true, st.Seq, st.ServedUpto, 1.0)
	return nil
}

func (c *Controller) runPrequeueAssignment(ctx context.Context, lease queue.Lease) error {
	if err := c.store.SetPrequeuePhase(ctx, lease, "assigning"); err != nil {
		return err
	}
	members, err := c.store.PrequeueMembers(ctx)
	if err != nil {
		return err
	}
	if err := ShuffleCrypto(members); err != nil {
		return err
	}
	if err := c.store.AssignPrequeue(ctx, lease, members); err != nil {
		return err
	}
	return c.store.SetPrequeuePhase(ctx, lease, "done")
}

// ShuffleCrypto performs an unbiased Fisher-Yates shuffle using crypto/rand.
func ShuffleCrypto(items []string) error {
	for i := len(items) - 1; i > 0; i-- {
		nBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(nBig.Int64())
		items[i], items[j] = items[j], items[i]
	}
	return nil
}

func (c *Controller) computeRedeemRatio(ctx context.Context, st queue.State, now time.Time) float64 {
	checkpoints, err := c.store.ReadCheckpoints(ctx)
	if err != nil || len(checkpoints) == 0 {
		return 1.0
	}
	cutoffMs := now.Add(-30 * time.Second).UnixMilli()
	var served30sAgo int64 = -1
	for _, cp := range checkpoints {
		if cp.TimeMs <= cutoffMs {
			served30sAgo = cp.ServedUpto
			break
		}
	}
	if served30sAgo < 100 {
		return 1.0
	}
	ratio := float64(st.Redeems) / float64(served30sAgo)
	return clampFloat(ratio, 0.33, 1.0)
}

func (c *Controller) updateMetrics(roomActive bool, seq, servedUpto int64, redeemRatio float64) {
	if c.metrics == nil {
		return
	}
	if roomActive {
		c.metrics.RoomActive.Set(1)
	} else {
		c.metrics.RoomActive.Set(0)
	}
	c.metrics.RoomSeq.Set(float64(seq))
	c.metrics.RoomServedUpto.Set(float64(servedUpto))
	c.metrics.RoomWaiting.Set(float64(max(0, seq-servedUpto)))
	c.metrics.RoomAdmitRate.Set(c.admitRate)
	c.metrics.RoomTicketsPerSec.Set(c.ticketsPerSec)
	c.metrics.RoomRedeemRatio.Set(redeemRatio)
}

func meanInt64(vals []int64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum int64
	for _, v := range vals {
		sum += v
	}
	return float64(sum) / float64(len(vals))
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
