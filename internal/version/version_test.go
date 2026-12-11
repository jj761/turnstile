package version

import "testing"

func TestString(t *testing.T) {
	if got := String("turnstile"); got != "turnstile "+Version {
		t.Fatalf("String(%q) = %q, want %q", "turnstile", got, "turnstile "+Version)
	}
}
