package crowd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestCrowdWaitingRoomAndPoWFlow(t *testing.T) {
	var step atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			c, err := r.Cookie("ts_pass")
			if err == nil && c.Value == "admitted-pass" {
				_, _ = w.Write([]byte("welcome"))
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body data-turnstile="room">queue</body></html>`))
		case "/__turnstile/challenge":
			_, _ = w.Write([]byte(`{"nonce":"n1","r":"deadbeef","bits":8}`))
		case "/__turnstile/join":
			var body struct {
				R        string `json:"r"`
				Solution uint64 `json:"solution"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sum := sha256.Sum256([]byte(body.R + ":" + strconv.FormatUint(body.Solution, 10)))
			if !hasLeadingZeroBits(sum[:], 8) {
				http.Error(w, "bad pow", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"status":"waiting","seq":1,"ahead":1,"eta_seconds":2,"poll_after_ms":10}`))
		case "/__turnstile/status":
			if step.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"status":"waiting","seq":1,"ahead":1,"eta_seconds":1,"poll_after_ms":10}`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "ts_pass", Value: "admitted-pass", Path: "/"}) //nolint:gosec // Local test server cookie over HTTP.
			_, _ = w.Write([]byte(`{"status":"admitted","seq":1,"redirect":"/"}`))
		case "/login":
			_, _ = w.Write([]byte("login"))
		case "/results":
			_, _ = w.Write([]byte(`<div data-page="results">ok</div>`))
		case "/results/marksheet":
			_, _ = w.Write([]byte(`<div data-page="marksheet">ok</div>`))
		}
	}))
	defer srv.Close()

	rec := NewRecorder(1)
	runner := NewRunner(RunConfig{
		Target:    srv.URL,
		ZeroThink: true,
		Profile:   ProfileConfig{Profile: "steady", Users: 1, Seed: 42},
	}, rec)
	defer runner.Close()

	now := time.Now()
	runner.RunUser(context.Background(), 0, now, now)

	u := rec.users[0]
	if u.Outcome != "served" || !u.UsedRoom || u.Seq != 1 || u.AdmittedMs == 0 || u.JoinSentMs == 0 {
		t.Fatalf("unexpected room user record: %+v", u)
	}
}
