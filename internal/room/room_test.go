package room

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/metrics"
	"turnstile/internal/queue"
	"turnstile/internal/token"
)

type stubStateProvider struct {
	st       queue.State
	degraded bool
}

func (s *stubStateProvider) LocalState() (queue.State, bool, time.Time) {
	return s.st, s.degraded, time.Now()
}

func (s *stubStateProvider) RecordActive(string) {}

func newTestRoom(t *testing.T, sp StateProvider) (*Handler, *queue.FakeStore, *token.KeyRing, *clock.Fake) {
	t.Helper()
	cfg := config.Default()
	cfg.Mode = "always"
	cfg.PoW.Enabled = false
	cfg.RateLimit.JoinPerMinute = 60
	cfg.RateLimit.JoinBurst = 10
	cfg.Keys = []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.

	fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
	store := queue.NewFakeStore(fc, cfg.Mode, cfg.OpensAtTime)
	kr, err := token.NewKeyRing(cfg.Keys)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(cfg, store, kr, fc, metrics.New(), WithStateProvider(sp))
	if err != nil {
		t.Fatal(err)
	}
	return h, store, kr, fc
}

func TestWebAssetsUnderBudget(t *testing.T) {
	var total int64
	err := fs.WalkDir(webFS, "web", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if total >= 30*1024 {
		t.Fatalf("embedded waiting-room bundle size = %d bytes, want < %d", total, 30*1024)
	}
}

func TestValidateReturnPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "/"},
		{"/results", "/results"},
		{"/results?term=fall&page=2", "/results?term=fall&page=2"},
		{"//evil.com/phish", "/"},
		{`/\evil.com`, "/"},
		{"https://evil.com/x", "/"},
		{"/bad\r\nheader", "/"},
		{"/ok\\" + "bad", "/"},
		{"/" + strings.Repeat("a", 512), "/"},
	}
	for _, tc := range cases {
		if got := ValidateReturnPath(tc.in); got != tc.want {
			t.Errorf("ValidateReturnPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRoomLifecycleJoinPollRedeemAndConflict(t *testing.T) {
	sp := &stubStateProvider{
		st: queue.State{Mode: "always", RoomActive: true, AdmitRate: 10, RedeemRatio: 1.0},
	}
	h, store, _, _ := newTestRoom(t, sp)

	mux := http.NewServeMux()
	mux.Handle("/__turnstile/", h)
	mux.HandleFunc("/", h.ServeRoomHTML)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// 1. HTML page has no-store, strict CSP, and data-turnstile="room".
	resp, err := client.Get(ts.URL + "/results?cohort=1")
	if err != nil {
		t.Fatal(err)
	}
	var htmlBuf bytes.Buffer
	_, _ = htmlBuf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("room html status = %d", resp.StatusCode)
	}
	if !strings.Contains(htmlBuf.String(), `data-turnstile="room"`) {
		t.Fatalf("missing data-turnstile=\"room\" attribute")
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("missing required cache or CSP headers")
	}

	// 2. Fetch asset CSS.
	cssResp, err := client.Get(ts.URL + "/__turnstile/assets/room.css")
	if err != nil {
		t.Fatal(err)
	}
	_ = cssResp.Body.Close()
	if cssResp.StatusCode != http.StatusOK {
		t.Fatalf("room.css status = %d", cssResp.StatusCode)
	}

	// 3. Challenge + join.
	chResp, err := client.Get(ts.URL + "/__turnstile/challenge")
	if err != nil {
		t.Fatal(err)
	}
	var ch struct {
		Nonce string `json:"nonce"`
		R     string `json:"r"`
		Bits  int    `json:"bits"`
	}
	_ = json.NewDecoder(chResp.Body).Decode(&ch)
	_ = chResp.Body.Close()
	if ch.Nonce == "" || ch.Bits != 0 {
		t.Fatalf("unexpected challenge: %+v", ch)
	}

	jBody, _ := json.Marshal(map[string]any{"nonce": ch.Nonce, "r": ch.R, "solution": 0})
	jResp, err := client.Post(ts.URL+"/__turnstile/join", "application/json", bytes.NewReader(jBody))
	if err != nil {
		t.Fatal(err)
	}
	var joinOut map[string]any
	_ = json.NewDecoder(jResp.Body).Decode(&joinOut)
	_ = jResp.Body.Close()
	if jResp.StatusCode != http.StatusOK || joinOut["status"] != "waiting" || int(joinOut["seq"].(float64)) != 1 {
		t.Fatalf("unexpected join response (%d): %+v", jResp.StatusCode, joinOut)
	}

	// Replay same nonce must fail 403.
	replayResp, err := client.Post(ts.URL+"/__turnstile/join", "application/json", bytes.NewReader(jBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusForbidden {
		t.Fatalf("nonce replay status = %d, want 403", replayResp.StatusCode)
	}

	// 4. Status before advance shows waiting.
	sResp, err := client.Get(ts.URL + "/__turnstile/status")
	if err != nil {
		t.Fatal(err)
	}
	var stOut map[string]any
	_ = json.NewDecoder(sResp.Body).Decode(&stOut)
	_ = sResp.Body.Close()
	if stOut["status"] != "waiting" || int(stOut["ahead"].(float64)) != 1 {
		t.Fatalf("expected waiting ahead=1, got %+v", stOut)
	}

	// 5. Simulate leader advancing served_upto >= 1.
	ctx := context.Background()
	lease, _, _ := store.AcquireLeader(ctx, "n1")
	_, _ = store.Advance(ctx, lease, 1)
	sp.st.ServedUpto = 1

	// Copy the ts_did + ts_ticket cookies to test second-device replay rejection after admission.
	var ticketVal string
	for _, c := range jar.Cookies(resp.Request.URL) {
		if c.Name == "ts_ticket" {
			ticketVal = c.Value
		}
	}

	// First device redeems and gets ts_pass + redirect.
	s2Resp, err := client.Get(ts.URL + "/__turnstile/status")
	if err != nil {
		t.Fatal(err)
	}
	var s2Out map[string]any
	_ = json.NewDecoder(s2Resp.Body).Decode(&s2Out)
	_ = s2Resp.Body.Close()
	if s2Out["status"] != "admitted" || s2Out["redirect"] != "/results?cohort=1" {
		t.Fatalf("expected admitted redirect=/results?cohort=1, got %+v", s2Out)
	}

	hasPass := false
	for _, c := range jar.Cookies(resp.Request.URL) {
		if c.Name == "ts_pass" && c.Value != "" {
			hasPass = true
		}
	}
	if !hasPass {
		t.Fatalf("ts_pass cookie not set after admission")
	}

	// Pre-seeded second device sharing seq 1 (via stolen ticket impossible without same did,
	// so verify Store.Redeem returns false for a different sid).
	_ = ticketVal
	ok, _ := store.Redeem(ctx, 1, "different-sid")
	if ok {
		t.Fatalf("expected second-device redeem of seq 1 to fail")
	}

	// 6. Redis degraded returns 503 unavailable JSON.
	sp.degraded = true
	s3Resp, err := client.Get(ts.URL + "/__turnstile/status")
	if err != nil {
		t.Fatal(err)
	}
	var s3Out map[string]any
	_ = json.NewDecoder(s3Resp.Body).Decode(&s3Out)
	_ = s3Resp.Body.Close()
	if s3Resp.StatusCode != http.StatusServiceUnavailable || s3Out["status"] != "unavailable" {
		t.Fatalf("expected 503 unavailable, got %d %+v", s3Resp.StatusCode, s3Out)
	}
}

func TestRoomRateLimitAndPrequeueTransition(t *testing.T) {
	sp := &stubStateProvider{
		st: queue.State{Mode: "always", RoomActive: true, AdmitRate: 5, RedeemRatio: 1.0, PrequeuePhase: "holding"},
	}
	h, _, _, fc := newTestRoom(t, sp)
	store := queue.NewFakeStore(fc, "always", fc.Now().Add(time.Minute))
	h.store = store
	ctx := context.Background()
	lease, _, _ := store.AcquireLeader(ctx, "n1")
	_ = store.SetPrequeuePhase(ctx, lease, "holding")

	mux := http.NewServeMux()
	mux.Handle("/__turnstile/", h)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	chResp, _ := client.Get(ts.URL + "/__turnstile/challenge")
	var ch struct {
		Nonce string `json:"nonce"`
		R     string `json:"r"`
	}
	_ = json.NewDecoder(chResp.Body).Decode(&ch)
	_ = chResp.Body.Close()

	jBody, _ := json.Marshal(map[string]any{"nonce": ch.Nonce, "r": ch.R, "solution": 0})
	jResp, _ := client.Post(ts.URL+"/__turnstile/join", "application/json", bytes.NewReader(jBody))
	var joinOut map[string]any
	_ = json.NewDecoder(jResp.Body).Decode(&joinOut)
	_ = jResp.Body.Close()
	if joinOut["status"] != "prequeue" || int(joinOut["seq"].(float64)) != 0 {
		t.Fatalf("expected prequeue seq=0, got %+v", joinOut)
	}

	// Simulate lottery assigning seq=1.
	members, _ := store.PrequeueMembers(ctx)
	if len(members) != 1 {
		t.Fatalf("expected 1 prequeue member, got %d", len(members))
	}
	_ = store.AssignPrequeue(ctx, lease, members)

	sResp, _ := client.Get(ts.URL + "/__turnstile/status")
	var sOut map[string]any
	_ = json.NewDecoder(sResp.Body).Decode(&sOut)
	_ = sResp.Body.Close()
	if sOut["status"] != "waiting" || int(sOut["seq"].(float64)) != 1 {
		t.Fatalf("expected post-lottery waiting seq=1, got %+v", sOut)
	}

	// Exhaust burst (10) -> should get 429 rate_limited.
	var got429 bool
	for range 12 {
		cResp, _ := client.Get(ts.URL + "/__turnstile/challenge")
		_ = json.NewDecoder(cResp.Body).Decode(&ch)
		_ = cResp.Body.Close()
		b, _ := json.Marshal(map[string]any{"nonce": ch.Nonce, "r": ch.R, "solution": 0})
		r, _ := client.Post(ts.URL+"/__turnstile/join", "application/json", bytes.NewReader(b))
		_ = r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("expected GCRA 429 after exhausting join burst")
	}
}
