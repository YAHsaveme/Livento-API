package middleware

import (
	"net"
	"net/http"
	"strings"
)

// TrustedRealIP uses Cloudflare's single-value connecting-IP header only when
// the deployment explicitly trusts Cloudflare as its only public ingress. It
// intentionally ignores X-Forwarded-For and X-Real-IP, which are easy for a
// client to seed with spoofed values across multiple proxies.
func TrustedRealIP(trustCloudflare bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if trustCloudflare {
				if clientIP := parseSingleIP(r.Header.Get("CF-Connecting-IP")); clientIP != nil {
					r.RemoteAddr = replaceRemoteIP(r.RemoteAddr, clientIP.String())
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func parseSingleIP(value string) net.IP {
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, ",") {
		return nil
	}
	return net.ParseIP(value)
}

func replaceRemoteIP(remoteAddress, clientIP string) string {
	_, port, err := net.SplitHostPort(strings.TrimSpace(remoteAddress))
	if err != nil || strings.TrimSpace(port) == "" {
		return clientIP
	}
	return net.JoinHostPort(clientIP, port)
}
