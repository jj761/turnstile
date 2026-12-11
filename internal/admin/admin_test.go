package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/gate"
	"turnstile/internal/metrics"
	"turnstile/internal/proxy"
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
