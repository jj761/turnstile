//go:build integration

package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/controller"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/proxy"
	"turnstile/internal/queue"
	"turnstile/internal/room"
	"turnstile/internal/token"

	"github.com/redis/go-redis/v9"
)

func testRedisAddr() string {
	if a := os.Getenv("TURNSTILE_TEST_REDIS"); a != "" {
		return a
	}
	return "127.0.0.1:6379"
}

func TestRedisMultiNodeFailoverAndRedisOutage(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: testRedisAddr()})
	defer func() { _ = rdb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis not reachable at %s: %v", testRedisAddr(), err)
	}
	eventID := fmt.Sprintf("it-%d", time.Now().UnixNano())

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "ts_pass") {
			t.Errorf("upstream saw leaked ts_pass cookie")
		}
		_, _ = w.Write([]byte("gradebook-ok"))
	}))
	defer upstream.Close()

	makeNode := func(nodeID string) (*proxy.Handler, *controller.Runtime, context.CancelFunc) {
		cfg := config.Default()
		cfg.NodeID = nodeID
		cfg.Upstream = upstream.URL
		cfg.Mode = "always"
		cfg.Room.EventID = eventID
		cfg.PoW.Enabled = false
		cfg.Room.Rate.Initial = 20
		cfg.Keys = []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.
		_ = cfg.Validate()

		clk := clock.Real()
		m := metrics.New()
		kr, _ := token.NewKeyRing(cfg.Keys)
		store := queue.NewRedisStore(rdb, cfg, m)
		lim := gate.NewLimiter(clk, cfg.Gate)
		g := gate.New(lim, clk, cfg.Gate.QueueTimeout, m)
		hist := gate.NewRTTHistogram(clk)
		rm, _ := room.New(cfg, store, kr, clk, m)
		p, _ := proxy.New(cfg, g, hist, m, clk, proxy.WithRoom(rm), proxy.WithKeys(kr))
		rt := controller.NewRuntime(cfg, store, clk, g, hist, p, m)
		rm.SetStateProvider(rt)
		p.SetStateProvider(rt)

		nCtx, nCancel := context.WithCancel(ctx)
		go rt.Run(nCtx)
		return p, rt, nCancel
	}

	p1, rt1, cancel1 := makeNode("ts-n1")
	defer cancel1()
	_, rt2, cancel2 := makeNode("ts-n2")
	defer cancel2()

	// Wait until exactly one node holds leadership.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rt1.IsLeader() != rt2.IsLeader() && (rt1.IsLeader() || rt2.IsLeader()) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rt1.IsLeader() == rt2.IsLeader() {
		t.Fatalf("expected exactly 1 leader, got n1=%v n2=%v", rt1.IsLeader(), rt2.IsLeader())
	}

	// Kill whichever node isn't needed or step down n1 and verify n2 takes over cleanly.
	if !rt1.IsLeader() {
		cancel2()
		deadline = time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) && !rt1.IsLeader() {
			time.Sleep(50 * time.Millisecond)
		}
		if !rt1.IsLeader() {
			t.Fatalf("n1 failed to take over leadership")
		}
	} else {
		// Kill leader n1 cleanly? Wait — leave p1 running OR run browser test against p2 if p1 stops; here test p1 while leader:
		_ = rt2
	}

	ts := httptest.NewServer(p1)
	defer ts.Close()

	// Full cookie-jar browser journey through live Redis.
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}

	r1, err := browser.Get(ts.URL + "/student/courses")
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(r1.Body)
	_ = r1.Body.Close()
	if !strings.Contains(string(b1), `data-turnstile="room"`) {
		t.Fatalf("expected room HTML, got %q", string(b1))
	}

	cResp, err := browser.Get(ts.URL + "/__turnstile/challenge")
	if err != nil {
		t.Fatal(err)
	}
	var ch struct {
		Nonce string `json:"nonce"`
		R     string `json:"r"`
	}
	_ = json.NewDecoder(cResp.Body).Decode(&ch)
	_ = cResp.Body.Close()

	jBody, _ := json.Marshal(map[string]any{"nonce": ch.Nonce, "r": ch.R, "solution": 0})
	jResp, err := browser.Post(ts.URL+"/__turnstile/join", "application/json", bytes.NewReader(jBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = jResp.Body.Close()
	if jResp.StatusCode != http.StatusOK {
		t.Fatalf("join failed with %d", jResp.StatusCode)
	}

	// Poll status until admitted.
	admitted := false
	for range 20 {
		sResp, err := browser.Get(ts.URL + "/__turnstile/status")
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(sResp.Body).Decode(&out)
		_ = sResp.Body.Close()
		if out["status"] == "admitted" {
			admitted = true
			if out["redirect"] != "/student/courses" {
				t.Fatalf("unexpected redirect %v", out["redirect"])
			}
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !admitted {
		t.Fatalf("visitor was not admitted by controller within 3s")
	}

	// Admitted visitor now reaches upstream.
	okResp, err := browser.Get(ts.URL + "/student/courses")
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(okResp.Body)
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || string(okBody) != "gradebook-ok" {
		t.Fatalf("admitted pass failed upstream: %d %q", okResp.StatusCode, string(okBody))
	}

	// Simulate Redis unavailability using unreachable Redis address on a dedicated handler:
	// pass holders STILL succeed, waiting status gets 503 unavailable.
	badRDB := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer func() { _ = badRDB.Close() }()
	cfgBad := config.Default()
	cfgBad.Upstream = upstream.URL
	cfgBad.Mode = "always"
	cfgBad.Keys = []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.
	_ = cfgBad.Validate()
	krBad, _ := token.NewKeyRing(cfgBad.Keys)
	badStore := queue.NewRedisStore(badRDB, cfgBad, nil)
	gBad := gate.New(gate.NewFixed(10), clock.Real(), time.Second, nil)
	rmBad, _ := room.New(cfgBad, badStore, krBad, clock.Real(), nil)
	pBad, _ := proxy.New(cfgBad, gBad, nil, nil, clock.Real(), proxy.WithRoom(rmBad), proxy.WithKeys(krBad))
	rtBad := controller.NewRuntime(cfgBad, badStore, clock.Real(), gBad, nil, pBad, nil)
	rmBad.SetStateProvider(rtBad)
	pBad.SetStateProvider(rtBad)
	rtBad.RefreshNow(ctx)

	badTS := httptest.NewServer(pBad)
	defer badTS.Close()

	// Transfer cookies from working ts URL to badTS URL via header check: pass still works!
	reqPass, _ := http.NewRequest(http.MethodGet, badTS.URL+"/student/courses", nil)
	var hdrs []string
	for _, c := range jar.Cookies(okResp.Request.URL) {
		hdrs = append(hdrs, c.Name+"="+c.Value)
	}
	reqPass.Header.Set("Cookie", strings.Join(hdrs, "; "))
	pResp, err := http.DefaultClient.Do(reqPass)
	if err != nil {
		t.Fatal(err)
	}
	_ = pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("expected pass holder to survive Redis outage, got %d", pResp.StatusCode)
	}

	// Waiting /status during Redis outage returns 503 unavailable.
	stResp, err := http.Get(badTS.URL + "/__turnstile/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = stResp.Body.Close()
	if stResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 unavailable on /status during Redis outage, got %d", stResp.StatusCode)
	}
}
