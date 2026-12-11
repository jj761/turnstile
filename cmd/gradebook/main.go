package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	"turnstile/internal/gradebook"
	"turnstile/internal/version"
)

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(version.String("gradebook"))
			return
		case "healthcheck":
			if err := runHealthcheck(); err != nil {
				fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
				os.Exit(1)
			}
			return
		case "seed":
			if err := runSeed(); err != nil {
				fmt.Fprintf(os.Stderr, "gradebook seed: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	if err := runServer(); err != nil {
		fmt.Fprintf(os.Stderr, "gradebook: %v\n", err)
		os.Exit(1)
	}
}

func runHealthcheck() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8081/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func loadConfig() gradebook.Config {
	return gradebook.Config{
		Listen:        envStr("GB_LISTEN", ":8081"),
		AdminListen:   envStr("GB_ADMIN_LISTEN", ":9082"),
		DatabaseURL:   envStr("GB_DATABASE_URL", "postgres://gradebook:dev-postgres-password@postgres:5432/gradebook?sslmode=disable"),
		Workers:       envInt("GB_WORKERS", 200),
		DBPool:        envInt("GB_DB_POOL", 30),
		NaiveSessions: envBool("GB_NAIVE_SESSIONS", true),
		LiveRank:      envBool("GB_LIVE_RANK", true),
		BcryptCost:    envInt("BCRYPT_COST", 6),
		AdminToken:    os.Getenv("GB_ADMIN_TOKEN"),
	}
}

func runSeed() error {
	cfg := loadConfig()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	store, err := gradebook.NewPGStore(ctx, cfg.DatabaseURL, int32(cfg.DBPool)) //nolint:gosec // bounded pool size
	if err != nil {
		return err
	}
	defer store.Close()
	return store.Seed(ctx, cfg.BcryptCost, os.Stdout)
}

func runServer() error {
	cfg := loadConfig()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var store *gradebook.PGStore
	var err error
	for range 20 {
		store, err = gradebook.NewPGStore(ctx, cfg.DatabaseURL, int32(cfg.DBPool)) //nolint:gosec // bounded pool size
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return err
	}
	defer store.Close()

	srv, err := gradebook.NewServer(cfg, store)
	if err != nil {
		return err
	}
	fmt.Printf("gradebook %s listening on %s (admin %s, workers=%d, db_pool=%d)\n",
		version.Version, cfg.Listen, cfg.AdminListen, cfg.Workers, cfg.DBPool)
	return srv.RunHTTP(ctx)
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}
