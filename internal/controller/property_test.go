package controller

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/queue"
)

// TestPropertyMultiNodeInterleavings verifies across 1,000 seeded runs that
// concurrent multi-node joins, multi-tab same-device deduplication, leader failover,
// and ticket redemptions preserve strict FIFO admission order without duplicates.
func TestPropertyMultiNodeInterleavings(t *testing.T) {
	ctx := context.Background()

	for seed := int64(1); seed <= 1000; seed++ {
		rng := rand.New(rand.NewSource(seed)) //nolint:gosec // Deterministic seeded RNG for property test.
		fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
		store := queue.NewFakeStore(fc, "always", time.Time{})

		nUsers := 5 + rng.Intn(12)
		deviceSeqs := make(map[string]int64, nUsers)

		// Interleave multi-tab joins across 3 conceptual Turnstile nodes.
		for step := 0; step < nUsers*2; step++ {
			u := rng.Intn(nUsers)
			did := fmt.Sprintf("did-%d", u)
			seq, err := store.Join(ctx, did)
			if err != nil {
				t.Fatalf("seed=%d join err: %v", seed, err)
			}
			if prev, ok := deviceSeqs[did]; ok {
				if seq != prev {
					t.Fatalf("seed=%d multi-tab same did %q got seq=%d then %d", seed, did, prev, seq)
				}
			} else {
				deviceSeqs[did] = seq
			}
		}

		// Randomly elect, advance, and force leader failovers.
		lease, won, err := store.AcquireLeader(ctx, "node-1")
		if err != nil || !won {
			t.Fatalf("seed=%d acquire node-1: won=%v err=%v", seed, won, err)
		}

		var prevServed int64
		for step := 0; step < len(deviceSeqs)+3; step++ {
			if rng.Intn(4) == 0 {
				// Simulate leader crash + lease expiry + failover to node-2.
				fc.Advance(4 * time.Second)
				oldLease := lease
				lease, won, err = store.AcquireLeader(ctx, "node-2")
				if err != nil || !won {
					t.Fatalf("seed=%d failover acquire: won=%v err=%v", seed, won, err)
				}
				if _, err := store.Advance(ctx, oldLease, 1); err == nil {
					t.Fatalf("seed=%d stale old lease succeeded after failover", seed)
				}
			}

			delta := int64(1 + rng.Intn(2))
			served, err := store.Advance(ctx, lease, delta)
			if err != nil {
				t.Fatalf("seed=%d advance err: %v", seed, err)
			}
			if served < prevServed {
				t.Fatalf("seed=%d served_upto moved backwards: %d -> %d", seed, prevServed, served)
			}
			prevServed = served
		}

		// Redeem in arbitrary polling order; each seq can only belong to one unique sid.
		perm := rng.Perm(len(deviceSeqs))
		for _, idx := range perm {
			seq := int64(idx + 1)
			ok, err := store.Redeem(ctx, seq, fmt.Sprintf("sid-%d", seq))
			if err != nil || !ok {
				t.Fatalf("seed=%d first redeem seq=%d failed: ok=%v err=%v", seed, seq, ok, err)
			}
			// Second distinct device trying to redeem same seq must fail.
			dupOK, err := store.Redeem(ctx, seq, fmt.Sprintf("attacker-%d", seq))
			if err != nil || dupOK {
				t.Fatalf("seed=%d second-device redeem seq=%d should fail", seed, seq)
			}
		}
	}
}

// TestPropertyPrequeueLeaderCrashMidAssignment verifies idempotent recovery when a leader
// sets phase="assigning" and crashes before writing ticket sequences.
func TestPropertyPrequeueLeaderCrashMidAssignment(t *testing.T) {
	ctx := context.Background()

	for seed := int64(1); seed <= 200; seed++ {
		rng := rand.New(rand.NewSource(seed)) //nolint:gosec // Deterministic seeded RNG for property test.
		fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
		opensAt := fc.Now().Add(5 * time.Second)
		store := queue.NewFakeStore(fc, "always", opensAt)

		cfg := config.Default()
		cfg.Mode = "always"
		cfg.OpensAtTime = opensAt

		nUsers := 3 + rng.Intn(15)
		dids := make([]string, nUsers)
		for i := range nUsers {
			dids[i] = fmt.Sprintf("pq-did-%d", i)
			seq, err := store.Join(ctx, dids[i])
			if err != nil || seq != 0 {
				t.Fatalf("seed=%d prequeue join %s: seq=%d err=%v", seed, dids[i], seq, err)
			}
		}

		lease1, won, _ := store.AcquireLeader(ctx, "node-1")
		if !won {
			t.Fatalf("seed=%d node-1 failed initial acquire", seed)
		}
		if err := store.SetPrequeuePhase(ctx, lease1, "assigning"); err != nil {
			t.Fatalf("seed=%d set assigning: %v", seed, err)
		}

		// node-1 dies mid-assignment; advance clock past opensAt and lease TTL.
		fc.Advance(6 * time.Second)

		lease2, won2, err := store.AcquireLeader(ctx, "node-2")
		if err != nil || !won2 {
			t.Fatalf("seed=%d node-2 failover acquire failed: %v", seed, err)
		}

		ctrl2 := New(cfg, store, fc, nil)
		st, _ := store.ReadState(ctx)
		ctrl2.ResetLocal(st)
		if err := ctrl2.Tick(ctx, lease2); err != nil {
			t.Fatalf("seed=%d recovery tick failed: %v", seed, err)
		}

		// Verify 1..N exact bijection across all pre-queue members with no duplicates or gaps.
		seen := make(map[int64]bool, nUsers)
		for _, did := range dids {
			seq, found, err := store.LookupDevice(ctx, did)
			if err != nil || !found || seq < 1 || seq > int64(nUsers) {
				t.Fatalf("seed=%d bad assignment for %s: seq=%d found=%v err=%v", seed, did, seq, found, err)
			}
			if seen[seq] {
				t.Fatalf("seed=%d duplicate seq %d assigned", seed, seq)
			}
			seen[seq] = true
		}
	}
}
