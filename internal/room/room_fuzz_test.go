package room

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"turnstile/internal/clock"
	"turnstile/internal/config"
	"turnstile/internal/pow"
	"turnstile/internal/queue"
	"turnstile/internal/token"
)

func FuzzValidateReturnPath(f *testing.F) {
	seeds := []string{
		"",
		"/",
		"/results?sem=8",
		"//evil.com/phish",
		`/\evil.com`,
		"https://evil.com",
		"/bad\r\nHeader: 1",
		"/" + strings.Repeat("x", 600),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := ValidateReturnPath(raw)
		if len(got) == 0 || len(got) > 512 || got[0] != '/' {
			t.Fatalf("unsafe return path returned for %q: %q", raw, got)
		}
		if strings.HasPrefix(got, "//") || strings.HasPrefix(got, `/\`) {
			t.Fatalf("protocol-relative return path returned: %q", got)
		}
	})
}

func FuzzJoinJSONBody(f *testing.F) {
	cfg := config.Default()
	cfg.Mode = "always"
	cfg.PoW = config.PoWConfig{Enabled: true, BaseBits: 8, MaxBits: 16, BaselineJoinRate: 50}
	cfg.RateLimit = config.RateLimitCfg{JoinPerMinute: 1_000_000_000, JoinBurst: 1_000_000_000}
	cfg.Keys = []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.

	fc := clock.NewFake(time.Unix(1700000000, 0).UTC())
	store := queue.NewFakeStore(fc, "always", time.Time{})
	kr, _ := token.NewKeyRing(cfg.Keys)
	sp := &stubStateProvider{st: queue.State{Mode: "always", RoomActive: true, AdmitRate: 10, RedeemRatio: 1.0}}
	h, err := New(cfg, store, kr, fc, nil, WithStateProvider(sp), WithPoW(pow.New(cfg.PoW)))
	if err != nil {
		f.Fatal(err)
	}

	f.Add([]byte(`{"nonce":"","r":"","solution":0}`), "dev1")
	f.Add([]byte(`{}`), "")
	f.Add([]byte(`not-json`), "dev1")
	f.Add([]byte(`{"solution":18446744073709551615}`), "dev2")

	f.Fuzz(func(_ *testing.T, body []byte, did string) {
		req := httptest.NewRequest(http.MethodPost, "/__turnstile/join", bytes.NewReader(body))
		if did != "" {
			req.AddCookie(&http.Cookie{Name: "ts_did", Value: did}) //nolint:gosec // Synthetic fuzz cookie.
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	})
}
