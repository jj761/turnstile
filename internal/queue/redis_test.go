package queue

import (
	"context"
	"errors"
	"testing"
	"time"
	"turnstile/internal/config"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestMiniredisStoreContract(t *testing.T) {
	mr := miniredis.RunT(t)
	now := time.Unix(1700000000, 0)
	mr.SetTime(now)

	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	cfg := config.Default()
	st := NewRedisStore(rdb, cfg, nil)

	advance := func(d time.Duration) {
		now = now.Add(d)
		mr.SetTime(now)
		mr.FastForward(d)
	}

	runStoreContract(t, st, advance)

	if err := st.Reset(context.Background()); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	s, err := st.ReadState(context.Background())
	if err != nil || s.Seq != 0 || s.ServedUpto != 0 {
		t.Fatalf("expected clean state after Reset, got %+v, err=%v", s, err)
	}
}

func TestMiniredisPrequeueAndNodeStats(t *testing.T) {
	mr := miniredis.RunT(t)
	now := time.Unix(1700000000, 0)
	mr.SetTime(now)

	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	cfg := config.Default()
	cfg.OpensAtTime = now.Add(60 * time.Second)
	st := NewRedisStore(rdb, cfg, nil)
	ctx := context.Background()

	seq, err := st.Join(ctx, "pre-a")
	if err != nil || seq != 0 {
		t.Fatalf("Join before open = %d, %v; want 0", seq, err)
	}
	_, _ = st.Join(ctx, "pre-b")

	lease, ok, err := st.AcquireLeader(ctx, "n1")
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := st.SetPrequeuePhase(ctx, lease, "assigning"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Join(ctx, "late"); !errors.Is(err, ErrAssigning) {
		t.Fatalf("expected ErrAssigning, got %v", err)
	}
	members, err := st.PrequeueMembers(ctx)
	if err != nil || len(members) != 2 {
		t.Fatalf("PrequeueMembers = %v, %v", members, err)
	}
	if err := st.AssignPrequeue(ctx, lease, []string{"pre-b", "pre-a"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPrequeuePhase(ctx, lease, "done"); err != nil {
		t.Fatal(err)
	}

	gotB, okB, _ := st.LookupDevice(ctx, "pre-b")
	gotA, okA, _ := st.LookupDevice(ctx, "pre-a")
	if !okB || !okA || gotB != 1 || gotA != 2 {
		t.Fatalf("unexpected prequeue seqs: b=%d a=%d", gotB, gotA)
	}

	// NodeStats publish/read.
	if err := st.PublishNodeStats(ctx, "n1", NodeStats{
		Requests:    50,
		Sheds:       2,
		InflightAvg: 10.5,
		Limit:       20,
		P95Ms:       123,
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := st.ReadNodeStats(ctx, 3*time.Second)
	if err != nil || len(stats) != 1 || stats[0].Limit != 20 {
		t.Fatalf("ReadNodeStats = %+v, %v", stats, err)
	}
}
