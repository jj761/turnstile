package controller

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/queue"
)

// TestClosedLoopSimulation verifies §6.10 acceptance criteria:
// burst of 20,000 users against a backend with capacity for ~1,500 active users (M/M/c queue),
// 5% queue abandonment, fake clock + FakeStore:
// - room activates within 5s
// - after 60s settling, p95 <= SLO in >= 95% of ticks
// - admit_rate stays within +-30% of its median during steady draining
// - every non-leaving user is admitted
// - room deactivates once line is empty.
func TestClosedLoopSimulation(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fc := clock.NewFake(start)

	cfg := config.Default()
	cfg.Mode = "auto"
	cfg.Room.SLOP95 = 300 * time.Millisecond
	cfg.Room.Activate = config.ActivateConfig{ShedRatio: 0.01, Ticks: 3}
	cfg.Room.Deactivate = config.DeactivateConfig{UtilBelow: 0.5, CalmSeconds: 60}
	cfg.Room.Rate = config.RoomRateConfig{
		Initial:        20,
		Min:            5,
		Max:            500,
		IncreasePct:    3.0,
		IncreaseMin:    2.0,
		DecreaseFactor: 0.85,
	}

	store := queue.NewFakeStore(fc, "auto", time.Time{})
	lease, ok, err := store.AcquireLeader(ctx, "node-1")
	if err != nil || !ok {
		t.Fatalf("AcquireLeader: %v", err)
	}
	ctrl := New(cfg, store, fc, nil)

	const (
		totalUsers     = 20000
		burstSeconds   = 30
		journeyMeanSec = 15.0 // 1,500 active users -> ~100 users/s sustainable throughput
		reqsPerUser    = 5.0  // 500 req/s at 100 users/s
		cServers       = 30   // M/M/c with 30 servers, mean service 45ms -> capacity 666 req/s
		meanServiceSec = 0.045
		gateLimit      = 32 // Gradient2 steady limit ~ c + sqrt(c) for 30 servers
	)

	rng := rand.New(rand.NewPCG(42, 7)) //nolint:gosec // deterministic simulation

	type simUser struct {
		id       int
		did      string
		seq      int64
		left     bool
		admitted bool
		doneAt   float64 // simulated second when inside journey finishes
	}

	// Pre-generate 20,000 arrival times (in seconds) over the 30s burst.
	arrivalsBySec := make([][]int, burstSeconds+1)
	users := make([]simUser, totalUsers)
	for i := range totalUsers {
		sec := rng.IntN(burstSeconds)
		users[i] = simUser{
			id:   i,
			did:  fmt.Sprintf("did-%d", i),
			left: rng.Float64() < 0.05,
		}
		arrivalsBySec[sec] = append(arrivalsBySec[sec], i)
	}

	var waitingQ []int // indices into users
	var inside []int   // active users inside the app
	activatedAt := -1
	deactivatedAt := -1

	type tickSample struct {
		sec       int
		p95Ms     float64
		admitRate float64
		waiting   int
		active    bool
	}
	var samples []tickSample

	// Simulate 1-second ticks up to 1,200 seconds.
	for sec := 0; sec < 1200; sec++ {
		fc.Advance(time.Second)
		if _, err := store.RenewLeader(ctx, lease); err != nil {
			t.Fatalf("RenewLeader: %v", err)
		}
		st, _ := store.ReadState(ctx)

		// Finish inside users whose journey completed.
		keptInside := inside[:0]
		for _, uid := range inside {
			if users[uid].doneAt > float64(sec) {
				keptInside = append(keptInside, uid)
			}
		}
		inside = keptInside

		// Process new arrivals for this second.
		var newPasses int64
		if sec < len(arrivalsBySec) {
			for _, uid := range arrivalsBySec[sec] {
				if st.RoomActive {
					seq, err := store.Join(ctx, users[uid].did)
					if err != nil {
						t.Fatalf("Join error: %v", err)
					}
					users[uid].seq = seq
					waitingQ = append(waitingQ, uid)
				} else {
					newPasses++
					dur := 10.0 + rng.Float64()*10.0
					users[uid].admitted = true
					users[uid].doneAt = float64(sec) + dur
					inside = append(inside, uid)
				}
			}
		}

		// Admit users whose seq <= st.ServedUpto (leaving users do not redeem).
		nextWaiting := waitingQ[:0]
		for _, uid := range waitingQ {
			u := &users[uid]
			if u.seq <= st.ServedUpto {
				if u.left {
					continue
				}
				ok, err := store.Redeem(ctx, u.seq, fmt.Sprintf("sid-%d", u.id))
				if err != nil || !ok {
					t.Fatalf("Redeem failed for uid=%d seq=%d: ok=%v err=%v", u.id, u.seq, ok, err)
				}
				dur := 10.0 + rng.Float64()*10.0
				u.admitted = true
				u.doneAt = float64(sec) + dur
				inside = append(inside, uid)
			} else {
				nextWaiting = append(nextWaiting, uid)
			}
		}
		waitingQ = nextWaiting

		// Simulate M/M/c backend latency & gate shedding for active users this second.
		reqRate := float64(len(inside)) * (reqsPerUser / journeyMeanSec)
		// Expected inflight requests in the gate (Little's law) & M/M/c p95.
		rho := reqRate / (float64(cServers) / meanServiceSec)
		var p95Ms float64
		var sheds int64
		var inflightAvg float64
		if rho >= 0.98 {
			// Saturated backend: RTT spikes and gate sheds excess requests.
			p95Ms = 1500.0
			inflightAvg = float64(gateLimit)
			sheds = int64(math.Max(1, (rho-0.95)*reqRate))
		} else {
			// M/M/c Erlang-C approximation for response time distribution.
			meanRespSec := meanServiceSec + erlangC(cServers, rho*float64(cServers))*meanServiceSec/(float64(cServers)*(1.0-rho))
			p95Ms = meanRespSec * 3.0 * 1000.0 // exponential-tail p95 ~ 3x mean
			inflightAvg = math.Min(float64(gateLimit), reqRate*meanRespSec)
		}

		if err := store.PublishNodeStats(ctx, "node-1", queue.NodeStats{
			Requests:    max(1, int64(reqRate)),
			Sheds:       sheds,
			InflightAvg: inflightAvg,
			Limit:       gateLimit,
			P95Ms:       p95Ms,
			NewPasses:   newPasses,
		}); err != nil {
			t.Fatal(err)
		}

		if err := ctrl.Tick(ctx, lease); err != nil {
			t.Fatalf("Tick %d: %v", sec, err)
		}
		after, _ := store.ReadState(ctx)

		if activatedAt < 0 && after.RoomActive {
			activatedAt = sec
		}
		if activatedAt >= 0 && deactivatedAt < 0 && !after.RoomActive {
			deactivatedAt = sec
		}

		samples = append(samples, tickSample{
			sec:       sec,
			p95Ms:     p95Ms,
			admitRate: after.AdmitRate,
			waiting:   len(waitingQ),
			active:    after.RoomActive,
		})

		if deactivatedAt >= 0 && len(inside) == 0 && len(waitingQ) == 0 {
			break
		}
	}

	if activatedAt < 0 || activatedAt > 5 {
		t.Fatalf("room activated at %ds, want <= 5s", activatedAt)
	}
	if deactivatedAt < 0 {
		t.Fatalf("room never deactivated after queue emptied")
	}

	// Verify all non-leaving users were admitted.
	for _, u := range users {
		if !u.left && !u.admitted {
			t.Fatalf("non-leaving user %d (seq=%d) was not admitted", u.id, u.seq)
		}
	}

	// After 60s settling period while room is active and draining:
	// 1) p95 <= SLO in >= 95% of ticks
	// 2) admit_rate stays within +-30% of its median while queue has waiting users.
	var settledTicks, sloOK int
	var steadyRates []float64
	for _, s := range samples {
		if s.sec >= activatedAt+60 && s.active {
			settledTicks++
			if s.p95Ms <= float64(cfg.Room.SLOP95.Milliseconds()) {
				sloOK++
			}
			if s.waiting > 500 {
				steadyRates = append(steadyRates, s.admitRate)
			}
		}
	}
	if settledTicks == 0 {
		t.Fatal("expected settled active ticks")
	}
	sloPct := 100.0 * float64(sloOK) / float64(settledTicks)
	if sloPct < 95.0 {
		for _, s := range samples {
			if s.sec >= activatedAt && s.sec <= activatedAt+160 && (s.sec%5 == 0 || s.p95Ms > 300) {
				t.Logf("t=%3d active=%v wait=%5d rate=%.1f p95=%.1fms", s.sec, s.active, s.waiting, s.admitRate, s.p95Ms)
			}
		}
		t.Fatalf("SLO compliance = %.2f%% (%d/%d), want >= 95%%", sloPct, sloOK, settledTicks)
	}

	if len(steadyRates) > 10 {
		sorted := append([]float64(nil), steadyRates...)
		sort.Float64s(sorted)
		med := sorted[len(sorted)/2]
		var outOfBand int
		for _, r := range steadyRates {
			if math.Abs(r-med)/med > 0.30 {
				outOfBand++
			}
		}
		if float64(outOfBand)/float64(len(steadyRates)) > 0.05 {
			t.Fatalf("admit_rate oscillated > +-30%% around median %.2f in %d/%d ticks", med, outOfBand, len(steadyRates))
		}
	}
}

func erlangC(c int, a float64) float64 {
	if a >= float64(c) {
		return 1.0
	}
	sum := 0.0
	term := 1.0
	for k := 0; k < c; k++ {
		if k > 0 {
			term *= a / float64(k)
		}
		sum += term
	}
	last := term * (a / float64(c)) / (1.0 - a/float64(c))
	return last / (sum + last)
}
