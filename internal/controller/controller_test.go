package controller

import (
	"context"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/queue"
)

func TestControllerBranchesAndPrequeue(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1700000000, 0)
	fc := clock.NewFake(start)

	cfg := config.Default()
	cfg.Mode = "auto"
	cfg.Room.Activate = config.ActivateConfig{ShedRatio: 0.01, Ticks: 2}
	cfg.Room.Deactivate = config.DeactivateConfig{UtilBelow: 0.5, CalmSeconds: 3}
	cfg.Room.MaxActiveUsers = 100

	store := queue.NewFakeStore(fc, "auto", time.Time{})
	lease, ok, err := store.AcquireLeader(ctx, "n1")
	if err != nil || !ok {
		t.Fatal(err)
	}
	ctrl := New(cfg, store, fc, nil)

	// 2 consecutive overloaded ticks activate auto mode.
	for range 2 {
		fc.Advance(time.Second)
		_, _ = store.RenewLeader(ctx, lease)
		_ = store.PublishNodeStats(ctx, "n1", queue.NodeStats{
			Requests: 100, Sheds: 5, InflightAvg: 20, Limit: 20, P95Ms: 400, NewPasses: 20,
		})
		if err := ctrl.Tick(ctx, lease); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := store.ReadState(ctx)
	if !st.RoomActive {
		t.Fatal("expected room_active after 2 overloaded ticks")
	}

	// Join 10 devices and verify paused pins admission to 0.
	for i := range 10 {
		_, _ = store.Join(ctx, string(rune('a'+i)))
	}
	_ = store.SetPaused(ctx, true)
	fc.Advance(time.Second)
	_, _ = store.RenewLeader(ctx, lease)
	_ = store.PublishNodeStats(ctx, "n1", queue.NodeStats{Requests: 100, InflightAvg: 5, Limit: 20, P95Ms: 50})
	if err := ctrl.Tick(ctx, lease); err != nil {
		t.Fatal(err)
	}
	st, _ = store.ReadState(ctx)
	if st.ServedUpto != 0 {
		t.Fatalf("expected served_upto=0 while paused, got %d", st.ServedUpto)
	}

	// Unpause and drain line, then 3 calm ticks deactivate room.
	_ = store.SetPaused(ctx, false)
	for range 10 {
		fc.Advance(time.Second)
		_, _ = store.RenewLeader(ctx, lease)
		_ = store.PublishNodeStats(ctx, "n1", queue.NodeStats{Requests: 100, InflightAvg: 4, Limit: 20, P95Ms: 40})
		if err := ctrl.Tick(ctx, lease); err != nil {
			t.Fatal(err)
		}
	}
	st, _ = store.ReadState(ctx)
	if st.ServedUpto != 10 || st.RoomActive {
		t.Fatalf("expected queue drained and room deactivated, got served=%d active=%v", st.ServedUpto, st.RoomActive)
	}
}

func TestControllerPrequeueShuffle(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1700000000, 0)
	fc := clock.NewFake(start)
	opensAt := start.Add(5 * time.Second)

	cfg := config.Default()
	cfg.OpensAtTime = opensAt
	store := queue.NewFakeStore(fc, "auto", opensAt)
	lease, _, _ := store.AcquireLeader(ctx, "n1")
	ctrl := New(cfg, store, fc, nil)

	for _, d := range []string{"d1", "d2", "d3", "d4", "d5"} {
		seq, err := store.Join(ctx, d)
		if err != nil || seq != 0 {
			t.Fatalf("expected prequeue seq=0, got %d, %v", seq, err)
		}
	}

	// Tick before opensAt holds room active with 0 served.
	fc.Advance(2 * time.Second)
	_, _ = store.RenewLeader(ctx, lease)
	if err := ctrl.Tick(ctx, lease); err != nil {
		t.Fatal(err)
	}
	st, _ := store.ReadState(ctx)
	if !st.RoomActive || st.Seq != 0 {
		t.Fatalf("expected active prequeue hold, got %+v", st)
	}

	// Advance past opensAt -> lottery assigns seq 1..5 (renewing within the 3s lease TTL).
	fc.Advance(2 * time.Second)
	_, _ = store.RenewLeader(ctx, lease)
	fc.Advance(2 * time.Second)
	_, _ = store.RenewLeader(ctx, lease)
	if err := ctrl.Tick(ctx, lease); err != nil {
		t.Fatal(err)
	}
	st, _ = store.ReadState(ctx)
	if st.PrequeuePhase != "done" || st.Seq != 5 {
		t.Fatalf("expected phase=done seq=5, got %+v", st)
	}
	for _, d := range []string{"d1", "d2", "d3", "d4", "d5"} {
		seq, found, _ := store.LookupDevice(ctx, d)
		if !found || seq < 1 || seq > 5 {
			t.Fatalf("device %s invalid seq=%d found=%v", d, seq, found)
		}
	}
}
