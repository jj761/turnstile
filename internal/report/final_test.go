package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPromoteFinal(t *testing.T) {
	runsDir := t.TempDir()
	outDir := t.TempDir()

	for _, exp := range []string{"E1", "E2"} {
		dir := filepath.Join(runsDir, "20261212T000000Z-"+exp)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "users.csv"),
			[]byte("id,arrival_ms,sched_lag_ms,join_sent_ms,joined_ms,admitted_ms,result_ms,done_ms,outcome,attempts,seq,first_ahead,first_eta_s\n"+
				"1,1000,1.0,1010,1015,1020,1100,1200,served,4,1,0,0\n"), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "timeseries.csv"),
			[]byte("sec,arrivals,users_in_system,users_waiting,users_inside,req_room,req_status,req_join,req_app,app_ok,err_timeout,err_conn,err_5xx,err_busy,err_other,app_p50_ms,app_p90_ms,app_p99_ms,app_max_ms\n"+
				"1,10,10,0,10,0,0,0,40,40,0,0,0,0,0,10,20,30,40\n"), 0o600)
		meta, _ := json.Marshal(RunMeta{Experiment: exp, Title: exp + " title", Scaled: false})
		_ = os.WriteFile(filepath.Join(dir, "run.json"), meta, 0o600)
		if _, err := GenerateRunReport(dir); err != nil {
			t.Fatalf("GenerateRunReport(%s): %v", exp, err)
		}
	}

	promoted, err := PromoteFinal(runsDir, outDir)
	if err != nil {
		t.Fatalf("PromoteFinal: %v", err)
	}
	if len(promoted) != 2 {
		t.Fatalf("promoted %d runs, want 2", len(promoted))
	}
	if _, err := os.Stat(filepath.Join(outDir, "headline.png")); err != nil {
		t.Fatalf("missing headline.png: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "README.md")); err != nil {
		t.Fatalf("missing results README.md: %v", err)
	}
}
