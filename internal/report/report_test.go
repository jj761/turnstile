package report

import (
	"os"
	"path/filepath"
	"testing"
	"turnstile/internal/crowd"
)

func TestGenerateRunReportFixture(t *testing.T) {
	dir := t.TempDir()
	rec := crowd.NewRecorder(3)
	rec.RecordUser(0, crowd.UserRecord{
		ID: 1, ArrivalMs: 1000, SchedLagMs: 1.5, JoinSentMs: 1010, JoinedMs: 1020,
		AdmittedMs: 65010, ResultMs: 65200, DoneMs: 65300, Outcome: "served", Attempts: 1,
		Seq: 1, FirstAhead: 10, FirstEtaS: 60,
	})
	rec.RecordUser(1, crowd.UserRecord{
		ID: 2, ArrivalMs: 1500, SchedLagMs: 2.0, JoinSentMs: 1510, JoinedMs: 1520,
		AdmittedMs: 65510, ResultMs: 65800, DoneMs: 65900, Outcome: "served", Attempts: 1,
		Seq: 2, FirstAhead: 11, FirstEtaS: 64,
	})
	rec.RecordUser(2, crowd.UserRecord{
		ID: 3, ArrivalMs: 2000, SchedLagMs: 2.5, Outcome: "left_queue",
	})
	rec.RecordRequest(crowd.ClassApp, true, crowd.ErrNone, 12000, true)
	rec.TickSecond(1)
	rec.RecordRequest(crowd.ClassApp, true, crowd.ErrNone, 24000, true)
	rec.TickSecond(2)

	if _, err := rec.WriteFiles(dir); err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}

	sum, err := GenerateRunReport(dir)
	if err != nil {
		t.Fatalf("GenerateRunReport: %v", err)
	}
	if sum.Served != 2 || sum.ServedPct != 100 || !sum.Valid {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if sum.EtaAccuracyPct == nil || *sum.EtaAccuracyPct > 10 {
		t.Fatalf("unexpected eta accuracy: %v", sum.EtaAccuracyPct)
	}
	for _, f := range []string{"report.md", "summary.json", "users.png", "latency.png", "throughput.png", "served_cdf.png", "ttr_cdf.png"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("missing generated file %s: %v", f, err)
		}
	}
}
