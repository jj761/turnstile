package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var validTestKey = "k1:" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaultsAndEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "turnstile.yaml")
	if err := os.WriteFile(cfgPath, []byte("mode: limiter\ngate:\n  algorithm: fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := mapEnv(map[string]string{
		"TURNSTILE_KEYS":                  validTestKey,
		"TURNSTILE_GATE_ALGORITHM":        "aimd",
		"TURNSTILE_GATE_AIMD_INITIAL":     "30",
		"TURNSTILE_COOKIES_SECURE":        "false",
		"TURNSTILE_ROOM_SLO_P95":          "250ms",
		"TURNSTILE_ADMIN_TOKEN":           "adm-tok",
		"TURNSTILE_POW_BASE_BITS":         "12",
		"TURNSTILE_POW_MAX_BITS":          "12",
		"TURNSTILE_ROOM_MAX_ACTIVE_USERS": "0",
	})

	cfg, err := Load(cfgPath, env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Mode != "limiter" {
		t.Fatalf("Mode = %q, want limiter", cfg.Mode)
	}
	if cfg.Gate.Algorithm != "aimd" {
		t.Fatalf("Gate.Algorithm = %q, want aimd", cfg.Gate.Algorithm)
	}
	if cfg.Gate.AIMD.Initial != 30 {
		t.Fatalf("AIMD.Initial = %d, want 30", cfg.Gate.AIMD.Initial)
	}
	if cfg.Cookies.Secure {
		t.Fatal("expected Cookies.Secure=false from env")
	}
	if cfg.Room.SLOP95 != 250*time.Millisecond {
		t.Fatalf("SLOP95 = %v, want 250ms", cfg.Room.SLOP95)
	}
	if len(cfg.Keys) != 1 || cfg.AdminToken != "adm-tok" {
		t.Fatalf("unexpected keys/admin token: %+v", cfg.Keys)
	}
}

func TestValidationListsAllErrors(t *testing.T) {
	env := mapEnv(map[string]string{ //nolint:gosec // intentional invalid test key
		"TURNSTILE_KEYS":              "short:" + base64.StdEncoding.EncodeToString([]byte("too-short")),
		"TURNSTILE_MODE":              "bogus",
		"TURNSTILE_UPSTREAM":          "not-a-url",
		"TURNSTILE_GATE_ALGORITHM":    "unknown",
		"TURNSTILE_GATE_AIMD_MIN":     "50",
		"TURNSTILE_GATE_AIMD_INITIAL": "10",
		"TURNSTILE_BYPASS_PATHS":      "[invalid-regex",
		"TURNSTILE_TRUSTED_PROXIES":   "not-a-cidr",
	})
	_, err := Load("", env)
	if err == nil {
		t.Fatal("expected validation errors")
	}
	msg := err.Error()
	for _, want := range []string{"key length", "mode", "upstream", "gate.algorithm", "gate.aimd bounds", "bypass_paths", "trusted_proxies"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected error %q in:\n%s", want, msg)
		}
	}
}
