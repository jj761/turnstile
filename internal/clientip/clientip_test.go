package clientip

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtractorRightToLeftAndIPv6Mask(t *testing.T) {
	_, cidr10, _ := net.ParseCIDR("10.0.0.0/8")
	_, cidr172, _ := net.ParseCIDR("172.16.0.0/12")
	ex := New([]*net.IPNet{cidr10, cidr172})

	// Trusted proxy forwards real client IP while client spoofed left XFF entry.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "172.18.0.5:43210"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 198.18.0.42, 10.0.0.2")
	if got := ex.Key(req); got != "198.18.0.42" {
		t.Fatalf("got key %q, want 198.18.0.42", got)
	}

	// Untrusted peer cannot spoof XFF.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "203.0.113.9:1234"
	req2.Header.Set("X-Forwarded-For", "198.18.0.99")
	if got := ex.Key(req2); got != "203.0.113.9" {
		t.Fatalf("untrusted peer bypassed XFF: %q", got)
	}

	// IPv6 addresses are normalized to /64 bucket key.
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.RemoteAddr = "172.18.0.5:43210"
	req3.Header.Set("X-Forwarded-For", "2001:db8:abcd:0012:dead:beef:cafe:1")
	if got := ex.Key(req3); got != "2001:db8:abcd:12::" {
		t.Fatalf("IPv6 key = %q, want 2001:db8:abcd:12::", got)
	}
}
