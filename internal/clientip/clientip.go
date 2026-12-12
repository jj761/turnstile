// Package clientip extracts trusted client IPs and /64 IPv6 keys from X-Forwarded-For headers.
package clientip

import (
	"net"
	"net/http"
	"strings"
)

// Extractor resolves real client IPs behind trusted reverse proxies.
type Extractor struct {
	trusted []*net.IPNet
}

// New constructs an Extractor trusting the given CIDR blocks.
func New(trusted []*net.IPNet) *Extractor {
	return &Extractor{trusted: trusted}
}

// IP returns the canonical client net.IP from r, walking X-Forwarded-For right-to-left only if peer is trusted.
func (e *Extractor) IP(r *http.Request) net.IP {
	peer := parseIP(hostOnly(r.RemoteAddr))
	if peer == nil {
		return nil
	}
	if !e.isTrusted(peer) {
		return peer
	}

	raw := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if raw == "" {
		return peer
	}
	parts := strings.Split(raw, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := parseIP(strings.TrimSpace(parts[i]))
		if ip == nil {
			return peer
		}
		if !e.isTrusted(ip) {
			return ip
		}
	}
	return peer
}

// Key returns the rate-limiting bucket key (IPv4 /32 or IPv6 /64 masked prefix).
func (e *Extractor) Key(r *http.Request) string {
	ip := e.IP(r)
	if ip == nil {
		return hostOnly(r.RemoteAddr)
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	masked := ip.Mask(net.CIDRMask(64, 128))
	return masked.String()
}

func (e *Extractor) isTrusted(ip net.IP) bool {
	for _, n := range e.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func hostOnly(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		return host
	}
	return addr
}

func parseIP(s string) net.IP {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return net.ParseIP(s)
}
