package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyIPRequiresTrustedPeer(t *testing.T) {
	for _, tc := range []struct{ name, peer, xff, real, cf, want string }{
		{"nginx client A", "10.0.1.12:4567", "203.0.113.1", "203.0.113.1", "", "203.0.113.1:4567"},
		{"nginx client B", "10.0.1.12:4567", "203.0.113.2", "203.0.113.2", "", "203.0.113.2:4567"},
		{"direct spoof", "198.51.100.2:4567", "203.0.113.1", "203.0.113.1", "203.0.113.1", "198.51.100.2:4567"},
		{"gateway single value", "10.0.1.12:4567", "203.0.113.7", "203.0.113.7", "", "203.0.113.7:4567"},
		{"client seeded chain", "10.0.1.12:4567", "192.0.2.9, 203.0.113.1", "", "", "203.0.113.1:4567"},
		{"real only", "10.0.1.12:4567", "", "2001:db8::5", "", "[2001:db8::5]:4567"},
		{"invalid chain", "10.0.1.12:4567", "bogus, 203.0.113.1", "", "", "10.0.1.12:4567"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.1.12/32")
			r := httptest.NewRequest("GET", "/login", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", tc.xff)
			r.Header.Set("X-Real-IP", tc.real)
			r.Header.Set("CF-Connecting-IP", tc.cf)
			TrustedRealIP(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.RemoteAddr != tc.want {
					t.Fatalf("got %s want %s", r.RemoteAddr, tc.want)
				}
			})).ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}
