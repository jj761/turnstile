package crowd

import (
	"testing"
	"time"
)

func TestGenerateArrivalsResultsDay(t *testing.T) {
	cfg := ProfileConfig{
		Profile:       "results_day",
		Users:         50000,
		Duration:      600 * time.Second,
		SpikeFraction: 0.2,
		SpikeSeconds:  30,
		Seed:          7,
	}
	a1, err := GenerateArrivals(cfg)
	if err != nil {
		t.Fatalf("GenerateArrivals: %v", err)
	}
	if len(a1) != 50000 {
		t.Fatalf("len = %d, want 50000", len(a1))
	}

	var inSpike int
	for i, d := range a1 {
		if d < 0 || d >= cfg.Duration {
			t.Fatalf("offset[%d] = %v out of range", i, d)
		}
		if i > 0 && d < a1[i-1] {
			t.Fatalf("not sorted at %d: %v < %v", i, d, a1[i-1])
		}
		if d < 30*time.Second {
			inSpike++
		}
	}
	if inSpike != 10000 {
		t.Fatalf("inSpike = %d, want 10000", inSpike)
	}

	a2, err := GenerateArrivals(cfg)
	if err != nil {
		t.Fatalf("second GenerateArrivals: %v", err)
	}
	for i := range a1 {
		if a1[i] != a2[i] {
			t.Fatalf("not deterministic at %d: %v != %v", i, a1[i], a2[i])
		}
	}
}

func TestGenerateArrivalsRampSteadyPrequeue(t *testing.T) {
	ramp, err := GenerateArrivals(ProfileConfig{
		Profile:  "ramp",
		Duration: 100 * time.Second,
		PeakRate: 20,
		Seed:     42,
	})
	if err != nil {
		t.Fatalf("ramp: %v", err)
	}
	if len(ramp) != 1000 {
		t.Fatalf("ramp len = %d, want 1000", len(ramp))
	}

	steady, err := GenerateArrivals(ProfileConfig{
		Profile:  "steady",
		Duration: 10 * time.Second,
		Rate:     50,
		Seed:     42,
	})
	if err != nil {
		t.Fatalf("steady: %v", err)
	}
	if len(steady) < 350 || len(steady) > 650 {
		t.Fatalf("steady len = %d, unexpected for rate 50 * 10s", len(steady))
	}

	pq, err := GenerateArrivals(ProfileConfig{
		Profile:       "prequeue",
		BeforeUsers:   200,
		BeforeSeconds: 10,
		AfterUsers:    100,
		AfterSeconds:  10,
		Seed:          42,
	})
	if err != nil {
		t.Fatalf("prequeue: %v", err)
	}
	if len(pq) != 300 {
		t.Fatalf("prequeue len = %d, want 300", len(pq))
	}
	if pq[199] >= 10*time.Second || pq[200] < 10*time.Second {
		t.Fatalf("prequeue split boundary unexpected: pq[199]=%v pq[200]=%v", pq[199], pq[200])
	}
}
