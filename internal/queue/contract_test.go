package queue

import (
	"context"
	"errors"
	"testing"
	"time"
	"turnstile/internal/clock"
)

func runStoreContract(t *testing.T, st Store, advance func(time.Duration)) {
	t.Helper()
	ctx := context.Background()

	// 1. Join sequential + idempotent per device.
	s1, err := st.Join(ctx, "dev-a")
	if err != nil || s1 != 1 {
		t.Fatalf("Join(dev-a) = %d, %v; want 1, nil", s1, err)
	}
	s1Again, err := st.Join(ctx, "dev-a")
	if err != nil || s1Again != 1 {
		t.Fatalf("repeat Join(dev-a) = %d, %v; want 1, nil", s1Again, err)
	}
	s2, err := st.Join(ctx, "dev-b")
	if err != nil || s2 != 2 {
		t.Fatalf("Join(dev-b) = %d, %v; want 2, nil", s2, err)
	}

	seq, found, err := st.LookupDevice(ctx, "dev-b")
	if err != nil || !found || seq != 2 {
		t.Fatalf("LookupDevice = %d, %v, %v", seq, found, err)
	}

	// 2. Leader acquisition, renewal, fencing, and failover.
	l1, ok, err := st.AcquireLeader(ctx, "node-1")
	if err != nil || !ok || l1.Epoch < 1 {
		t.Fatalf("AcquireLeader(node-1) = %+v, %v, %v", l1, ok, err)
	}
	lOther, ok, err := st.AcquireLeader(ctx, "node-2")
	if err != nil || ok || lOther.Node != "node-1" {
		t.Fatalf("expected node-2 to lose election, got %+v, %v, %v", lOther, ok, err)
	}

	// Advance clock by 2s and renew.
	advance(2 * time.Second)
	renewed, err := st.RenewLeader(ctx, l1)
	if err != nil || !renewed {
		t.Fatalf("RenewLeader = %v, %v", renewed, err)
	}

	// Advance past 3s TTL without renewing -> node-2 takes over with higher epoch; old lease fenced.
	advance(4 * time.Second)
	l2, ok, err := st.AcquireLeader(ctx, "node-2")
	if err != nil || !ok || l2.Epoch <= l1.Epoch {
		t.Fatalf("expected node-2 takeover with higher epoch, got %+v, %v, %v", l2, ok, err)
	}
	if _, err := st.Advance(ctx, l1, 1); !errors.Is(err, ErrNotLeader) {
		t.Fatalf("expected ErrNotLeader for stale lease, got %v", err)
	}
	if err := st.WriteControl(ctx, l1, ControlFields{RoomActive: true}); !errors.Is(err, ErrNotLeader) {
		t.Fatalf("expected ErrNotLeader on stale WriteControl, got %v", err)
	}

	// 3. Valid Advance capped at seq=2 and WriteControl reflected in ReadState.
	served, err := st.Advance(ctx, l2, 10)
	if err != nil || served != 2 {
		t.Fatalf("Advance(10) = %d, %v; want 2, nil", served, err)
	}
	if err := st.WriteControl(ctx, l2, ControlFields{
		RoomActive:    true,
		AdmitRate:     12.5,
		TicketsPerSec: 12.0,
		RedeemRatio:   0.95,
		JoinRate:      20.0,
	}); err != nil {
		t.Fatalf("WriteControl: %v", err)
	}
	state, err := st.ReadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !state.RoomActive || state.ServedUpto != 2 || state.Seq != 2 || state.AdmitRate != 12.5 {
		t.Fatalf("unexpected state: %+v", state)
	}

	// 4. Redeem: once, idempotent retry, reject mismatch.
	ok, err = st.Redeem(ctx, 1, "sid-1")
	if err != nil || !ok {
		t.Fatalf("first Redeem = %v, %v", ok, err)
	}
	ok, err = st.Redeem(ctx, 1, "sid-1")
	if err != nil || !ok {
		t.Fatalf("idempotent Redeem = %v, %v", ok, err)
	}
	ok, err = st.Redeem(ctx, 1, "sid-other")
	if err != nil || ok {
		t.Fatalf("expected mismatch Redeem=false, got %v, %v", ok, err)
	}

	// 5. PoW nonce single-use.
	fresh, err := st.UsePoWNonce(ctx, "nonce-1")
	if err != nil || !fresh {
		t.Fatalf("first UsePoWNonce = %v, %v", fresh, err)
	}
	fresh, err = st.UsePoWNonce(ctx, "nonce-1")
	if err != nil || fresh {
		t.Fatalf("reused UsePoWNonce = %v, %v", fresh, err)
	}

	// 6. GCRA join rate limit.
	for i := range 3 {
		allowed, _, err := st.AllowJoin(ctx, "198.18.1.1", 60, 3)
		if err != nil || !allowed {
			t.Fatalf("burst %d expected allowed, got %v, %v", i, allowed, err)
		}
	}
	allowed, retryAfter, err := st.AllowJoin(ctx, "198.18.1.1", 60, 3)
	if err != nil || allowed || retryAfter <= 0 {
		t.Fatalf("expected GCRA deny after burst, got allowed=%v retry=%v err=%v", allowed, retryAfter, err)
	}

	// 7. Active users HLL.
	if err := st.AddActive(ctx, []string{"s1", "s2", "s1"}); err != nil {
		t.Fatal(err)
	}
	cnt, err := st.ActiveCount(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("ActiveCount = %d, %v; want 2", cnt, err)
	}
}

func TestFakeStoreContract(t *testing.T) {
	fc := clock.NewFake(time.Unix(1700000000, 0))
	fs := NewFakeStore(fc, "auto", time.Time{})
	runStoreContract(t, fs, fc.Advance)
}

func TestFakeStorePrequeueFlow(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1700000000, 0)
	fc := clock.NewFake(start)
	opensAt := start.Add(60 * time.Second)
	fs := NewFakeStore(fc, "auto", opensAt)

	seq, err := fs.Join(ctx, "pre-1")
	if err != nil || seq != 0 {
		t.Fatalf("expected prequeue seq=0, got %d, %v", seq, err)
	}
	_, _ = fs.Join(ctx, "pre-2")

	fc.Advance(61 * time.Second)
	lease, ok, err := fs.AcquireLeader(ctx, "n1")
	if err != nil || !ok {
		t.Fatalf("AcquireLeader: %v", err)
	}
	if err := fs.SetPrequeuePhase(ctx, lease, "assigning"); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Join(ctx, "late-1"); !errors.Is(err, ErrAssigning) {
		t.Fatalf("expected ErrAssigning during assignment, got %v", err)
	}
	members, err := fs.PrequeueMembers(ctx)
	if err != nil || len(members) != 2 {
		t.Fatalf("PrequeueMembers = %v, %v", members, err)
	}
	if err := fs.AssignPrequeue(ctx, lease, []string{"pre-2", "pre-1"}); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetPrequeuePhase(ctx, lease, "done"); err != nil {
		t.Fatal(err)
	}

	s1, ok, _ := fs.LookupDevice(ctx, "pre-1")
	s2, ok2, _ := fs.LookupDevice(ctx, "pre-2")
	if !ok || !ok2 || s2 != 1 || s1 != 2 {
		t.Fatalf("unexpected assigned seqs: pre-2=%d pre-1=%d", s2, s1)
	}
	s3, err := fs.Join(ctx, "post-1")
	if err != nil || s3 != 3 {
		t.Fatalf("post-opening Join = %d, %v; want 3", s3, err)
	}
}
