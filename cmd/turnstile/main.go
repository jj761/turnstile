package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	"turnstile/internal/admin"
	"turnstile/internal/clientip"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/controller"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/pow"
	"turnstile/internal/proxy"
	"turnstile/internal/queue"
	"turnstile/internal/room"
	"turnstile/internal/token"
	"turnstile/internal/version"

	"github.com/redis/go-redis/v9"
)

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(version.String("turnstile"))
			return
		case "healthcheck":
			if err := runHealthcheck(); err != nil {
				fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	if err := runServer(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "turnstile: %v\n", err)
		os.Exit(1)
	}
}

func runHealthcheck() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8080/__turnstile/healthz", nil)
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

func runServer(args []string) error {
	fs := flag.NewFlagSet("turnstile", flag.ContinueOnError)
	cfgPath := fs.String("config", os.Getenv("TURNSTILE_CONFIG"), "Path to turnstile.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cfgPath == "" {
		if _, err := os.Stat("/etc/turnstile/turnstile.yaml"); err == nil {
			*cfgPath = "/etc/turnstile/turnstile.yaml"
		}
	}

	cfg, err := config.Load(*cfgPath, os.Getenv)
	if err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	clk := clock.Real()
	m := metrics.New()

	keys, err := token.NewKeyRing(cfg.Keys)
	if err != nil {
		return fmt.Errorf("signing keys: %w", err)
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:         cfg.Redis.Addr,
		Password:     cfg.Redis.Password,
		DB:           cfg.Redis.DB,
		PoolSize:     64,
		DialTimeout:  time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
	})
	defer func() { _ = rdb.Close() }()

	store := queue.NewRedisStore(rdb, cfg, m)

	limiter := gate.NewLimiter(clk, cfg.Gate)
	g := gate.New(limiter, clk, cfg.Gate.QueueTimeout, m)
	hist := gate.NewRTTHistogram(clk)

	ipEx := clientip.New(cfg.TrustedCIDRs)
	powV := pow.New(cfg.PoW)
	rm, err := room.New(cfg, store, keys, clk, m, room.WithIPKeyFunc(ipEx.Key), room.WithPoW(powV))
	if err != nil {
		return fmt.Errorf("init room: %w", err)
	}
	p, err := proxy.New(cfg, g, hist, m, clk, proxy.WithRoom(rm), proxy.WithKeys(keys))
	if err != nil {
		return err
	}

	rt := controller.NewRuntime(cfg, store, clk, g, hist, p, m)
	rm.SetStateProvider(rt)
	p.SetStateProvider(rt)

	adm := admin.New(cfg, p, g, m, admin.WithStore(store), admin.WithRuntime(rt))

	mainSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           p,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	admSrv := &http.Server{
		Addr:              cfg.AdminListen,
		Handler:           adm.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rtDone := make(chan struct{})
	go func() {
		defer close(rtDone)
		rt.Run(ctx)
	}()

	errCh := make(chan error, 2)
	go func() {
		if err := mainSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		if err := admSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	log.Info("turnstile started",
		"version", version.Version,
		"node_id", cfg.NodeID,
		"listen", cfg.Listen,
		"admin_listen", cfg.AdminListen,
		"upstream", cfg.Upstream,
		"mode", cfg.Mode,
		"algorithm", cfg.Gate.Algorithm,
		"redis", cfg.Redis.Addr,
	)

	select {
	case <-ctx.Done():
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()
		_ = mainSrv.Shutdown(shutCtx)
		_ = admSrv.Shutdown(shutCtx)
		<-rtDone
		return nil
	case err := <-errCh:
		cancel()
		<-rtDone
		return err
	}
}
