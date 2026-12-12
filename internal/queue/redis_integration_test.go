//go:build integration

package queue

import (
	"context"
	"os"
	"testing"
	"time"
	"turnstile/internal/config"

	"github.com/redis/go-redis/v9"
)

func TestRedisStoreIntegrationAndFencing(t *testing.T) {
	addr := os.Getenv("REDIS_TEST_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer func() { _ = rdb.Close() }()

	ctx := context.Background()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping redis %s: %v", addr, err)
	}

	cfg := config.Default()
	cfg.Room.EventID = "integ-contract"
	st := NewRedisStore(rdb, cfg, nil)
	if err := st.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Reset(ctx) }()

	// Run shared store contract (real clock sleep for lease expiry).
	runStoreContract(t, st, time.Sleep)
}
