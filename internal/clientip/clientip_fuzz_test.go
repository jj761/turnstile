package clientip

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func FuzzExtractorKey(f *testing.F) {
	_, c1, _ := net.ParseCIDR("10.0.0.0/8")
	_, c2, _ := net.ParseCIDR("172.16.0.0/12")
	ex := New([]*net.IPNet{c1, c2})

	f.Add("172.18.0.5:43210", "1.2.3.4, 198.18.0.10, 10.0.0.1")
	f.Add("203.0.113.1:80", "198.18.0.1")
	f.Add("172.16.0.1:80", "2001:db8:1:2:3:4:5:6")
	f.Add("[::1]:1234", "")
	f.Add("invalid", ",,,")

	f.Fuzz(func(_ *testing.T, remoteAddr, xff string) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		_ = ex.Key(req)
	})
}
