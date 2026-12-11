package version

import "fmt"

// Version is overridden at build time via -ldflags "-X turnstile/internal/version.Version=...".
var Version = "dev"

// String returns a formatted version line for a binary.
func String(name string) string {
	return fmt.Sprintf("%s %s", name, Version)
}
