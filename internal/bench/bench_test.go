package bench

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSpecValidationAndCommandConstruction(t *testing.T) {
	s := Spec{
		Name:   "E1",
		Title:  "Baseline collapse",
		Target: "http://haproxy:8001",
		Crowd: CrowdSpec{
			Profile:  "results_day",
			Users:    50000,
			Duration: 600 * time.Second,
			Seed:     7,
		},
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("expected valid spec, got %v", err)
	}

	cf := []string{"-f", "a.yml", "-f", "b.yml"}
	upArgs := strings.Join(BuildUpArgs(cf, s), " ")
	if strings.Contains(upArgs, "--scale turnstile=") {
		t.Fatalf("did not expect turnstile scale when nodes=0: %s", upArgs)
	}

	s.Turnstile.Nodes = 3
	upArgsWithTS := strings.Join(BuildUpArgs(cf, s), " ")
	if !strings.Contains(upArgsWithTS, "--scale turnstile=3") {
		t.Fatalf("expected --scale turnstile=3 in %s", upArgsWithTS)
	}

	crowdArgs := strings.Join(BuildCrowdArgs(cf, s, filepath.FromSlash("/tmp/out"), 0.2), " ")
	if !strings.Contains(crowdArgs, "--scale-users 0.2000") || !strings.Contains(crowdArgs, "--users 50000") {
		t.Fatalf("unexpected crowd args: %s", crowdArgs)
	}

	bad := Spec{Name: "bad"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid spec")
	}
}
