package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
)

func TestAdminEndpointsAndAuth(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream = "http://localhost:8081"
	cfg.AdminToken = "adm-secret"
	cfg.AllowReset = true
	_ = cfg.Validate()

	clk := clock.Real()
	m := metrics.New()
	g := gate.New(gate.NewFixed(50), clk, time.Second, m)
	p, err := proxy.New(cfg, g, gate.NewRTTHistogram(clk), m, clk)
	if err != nil {
		t.Fatal(err)
	}
	adm := New(cfg, p, g, m)
	ts := httptest.NewServer(adm.Handler())
	defer ts.Close()

	// Unauthenticated request rejected.
	resp, err := http.Get(ts.URL + "/admin/state")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	// Authenticated mode update + state check.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/admin/mode", strings.NewReader(`{"mode":"limiter"}`))
	req.Header.Set("Authorization", "Bearer adm-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/mode status = %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/admin/state", nil)
	req.Header.Set("Authorization", "Bearer adm-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var st StateResponse
	_ = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if st.Mode != "limiter" || st.GateLimit != 50 {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestAdminPauseRateResetAndUI(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream = "http://localhost:8081"
	cfg.AllowReset = true
	_ = cfg.Validate()

	fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
	store := queue.NewFakeStore(fc, "auto", time.Time{})
	m := metrics.New()
	g := gate.New(gate.NewFixed(25), fc, time.Second, m)
	p, err := proxy.New(cfg, g, nil, m, fc)
	if err != nil {
		t.Fatal(err)
	}
	rt := controller.NewRuntime(cfg, store, fc, g, nil, p, m)
	p.SetStateProvider(rt)
	adm := New(cfg, p, g, m, WithStore(store), WithRuntime(rt))
	ts := httptest.NewServer(adm.Handler())
	defer ts.Close()

	// Pause, set rate, verify state, reset, and UI.
	resp, err := http.Post(ts.URL+"/admin/pause", "application/json", strings.NewReader("{}"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("pause failed: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = http.Post(ts.URL+"/admin/rate", "application/json", strings.NewReader(`{"min":10,"max":150}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rate failed: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(ts.URL + "/admin/state")
	if err != nil {
		t.Fatal(err)
	}
	var st StateResponse
	_ = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if !st.Paused || st.MinRate != 10 || st.MaxRate != 150 {
		t.Fatalf("unexpected state after pause+rate: %+v", st)
	}

	resp, err = http.Post(ts.URL+"/admin/resume", "application/json", strings.NewReader("{}"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("resume failed: %v", err)
	}
	_ = resp.Body.Close()

	_, _ = store.Join(context.Background(), "dev1")
	resp, err = http.Post(ts.URL+"/admin/reset", "application/json", strings.NewReader("{}"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("reset failed: %v", err)
	}
	_ = resp.Body.Close()
	qst, _ := store.ReadState(context.Background())
	if qst.Seq != 0 {
		t.Fatalf("expected seq reset to 0, got %d", qst.Seq)
	}

	uiResp, err := http.Get(ts.URL + "/admin/ui")
	if err != nil || uiResp.StatusCode != http.StatusOK {
		t.Fatalf("admin ui failed: %v", err)
	}
	_ = uiResp.Body.Close()
}
