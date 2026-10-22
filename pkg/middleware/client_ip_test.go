package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedRealIPUsesOnlyValidCloudflareHeader(t *testing.T) {
	tests := []struct {
		name            string
		trustCloudflare bool
		cloudflareIP    string
		forwardedFor    string
		wantRemote      string
	}{
		{name: "production alone cannot trust IPv4", trustCloudflare: true, cloudflareIP: "203.0.113.9", forwardedFor: "198.51.100.2", wantRemote: "10.0.1.12:4567"},
		{name: "production alone cannot trust IPv6", trustCloudflare: true, cloudflareIP: "2001:db8::5", wantRemote: "10.0.1.12:4567"},
		{name: "untrusted deployment", trustCloudflare: false, cloudflareIP: "203.0.113.9", wantRemote: "10.0.1.12:4567"},
		{name: "missing Cloudflare header ignores XFF", trustCloudflare: true, forwardedFor: "198.51.100.2", wantRemote: "10.0.1.12:4567"},
		{name: "rejects multi-value header", trustCloudflare: true, cloudflareIP: "203.0.113.9, 198.51.100.2", wantRemote: "10.0.1.12:4567"},
		{name: "rejects malformed header", trustCloudflare: true, cloudflareIP: "not-an-ip", wantRemote: "10.0.1.12:4567"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TRUSTED_PROXY_CIDRS", "")
			request := httptest.NewRequest(http.MethodGet, "https://api.livento.me/healthz", nil)
			request.RemoteAddr = "10.0.1.12:4567"
			request.Header.Set("CF-Connecting-IP", test.cloudflareIP)
			request.Header.Set("X-Forwarded-For", test.forwardedFor)

			TrustedRealIP(test.trustCloudflare)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if r.RemoteAddr != test.wantRemote {
					t.Fatalf("RemoteAddr = %q, want %q", r.RemoteAddr, test.wantRemote)
				}
			})).ServeHTTP(httptest.NewRecorder(), request)
		})
	}
}
