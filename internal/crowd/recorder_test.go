package crowd

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"turnstile/internal/clock"
)

func TestRecorderAndSchedulerDryRun(t *testing.T) {
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fc := clock.NewFake(start)

	offsets := []time.Duration{
		0,
		100 * time.Millisecond,
		500 * time.Millisecond,
		1500 * time.Millisecond,
	}
	rec := NewRecorder(len(offsets))
	var out bytes.Buffer

	done := make(chan struct{})
	go func() {
		RunSchedule(context.Background(), fc, offsets, rec, &out, func(_ context.Context, idx int, st, act time.Time) {
			rec.UserStarted()
			rec.RecordRequest(ClassApp, true, ErrNone, 2500, true)
			rec.RecordUser(idx, UserRecord{
				ID:         idx + 1,
				ArrivalMs:  act.UnixMilli(),
				SchedLagMs: float64(act.Sub(st).Microseconds()) / 1000.0,
				ResultMs:   act.UnixMilli() + 2,
				DoneMs:     act.UnixMilli() + 2,
				Outcome:    "served",
				Attempts:   1,
			})
			rec.UserFinished()
		})
		close(done)
	}()

	for i := 0; i < 20; i++ {
		select {
		case <-done:
			goto finished
		default:
			fc.Advance(100 * time.Millisecond)
			time.Sleep(2 * time.Millisecond)
		}
	}
finished:
	<-done

	dir := t.TempDir()
	sum, err := rec.WriteFiles(dir)
	if err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}
	if sum.Users != 4 || sum.Served != 4 || !sum.Valid {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	for _, f := range []string{"users.csv", "timeseries.csv", "summary.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
}

func TestJourneyRetriesAndGiveUp(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch r.URL.Path {
		case "/":
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`<div data-turnstile="busy">busy</div>`))
				return
			}
			_, _ = w.Write([]byte(`<html><body>home</body></html>`))
		case "/login":
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`<form></form>`))
				return
			}
			http.Redirect(w, r, "/results?sem=8", http.StatusSeeOther)
		case "/results":
			_, _ = w.Write([]byte(`<div data-page="results">SGPA 9.1</div>`))
		case "/results/marksheet":
			_, _ = w.Write([]byte(`<div data-page="marksheet">all</div>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rec := NewRecorder(1)
	cfg := RunConfig{
		Target:    srv.URL,
		IPPool:    100,
		ZeroThink: true,
		Profile: ProfileConfig{
			Profile:  "steady",
			Rate:     1,
			Duration: time.Second,
			Seed:     1,
		},
	}
	runner := NewRunner(cfg, rec)
	runner.RunUser(context.Background(), 0, time.Now(), time.Now())

	sum := rec.BuildSummary()
	if sum.Served != 1 {
		t.Fatalf("expected served=1, got %+v", sum)
	}
	if rec.users[0].Attempts < 2 {
		t.Fatalf("expected >= 2 attempts on / due to 503 retry, got %d", rec.users[0].Attempts)
	}

	// Test give_up after 8 failures.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	recFail := NewRecorder(1)
	cfgFail := cfg
	cfgFail.Target = failSrv.URL
	runnerFail := NewRunner(cfgFail, recFail)
	runnerFail.RunUser(context.Background(), 0, time.Now(), time.Now())
	if recFail.users[0].Outcome != "gave_up" {
		t.Fatalf("expected gave_up, got %q", recFail.users[0].Outcome)
	}
	if recFail.users[0].Attempts != 8 {
		t.Fatalf("expected 8 attempts, got %d", recFail.users[0].Attempts)
	}
}
