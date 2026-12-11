package report

import (
	"math/rand/v2"
	"testing"
)

func countInversionsBrute(samples []InversionSample) int64 {
	var inv int64
	for i := range samples {
		a := samples[i]
		if a.JoinSentMs <= 0 || a.JoinedMs <= 0 || a.Seq <= 0 {
			continue
		}
		for j := range samples {
			if i == j {
				continue
			}
			b := samples[j]
			if b.JoinSentMs <= 0 || b.JoinedMs <= 0 || b.Seq <= 0 {
				continue
			}
			if a.JoinedMs < b.JoinSentMs && a.Seq > b.Seq {
				inv++
			}
		}
	}
	return inv
}

func TestCountOrderInversionsMatchesBruteForce(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99)) //nolint:gosec // deterministic PRNG for unit test
	for trial := range 50 {
		n := 100
		samples := make([]InversionSample, n)
		for i := range n {
			sent := int64(rng.IntN(500))
			joined := sent + int64(rng.IntN(40))
			seq := int64(1 + rng.IntN(60))
			if rng.IntN(20) == 0 {
				seq = 0 // missing join
			}
			samples[i] = InversionSample{
				JoinSentMs: sent,
				JoinedMs:   joined,
				Seq:        seq,
			}
		}
		got := CountOrderInversions(samples)
		want := countInversionsBrute(samples)
		if got != want {
			t.Fatalf("trial %d: CountOrderInversions = %d, want %d", trial, got, want)
		}
	}
}
