package middleware

import (
	"net"
	"net/http"
	"os"
	"strings"
)

// TrustedRealIP accepts forwarded addresses only from explicitly trusted peers.
// The legacy argument is retained for callers; APP_ENV never establishes trust.
// TRUSTED_PROXY_CIDRS defaults to empty (all forwarded headers ignored).
func TrustedRealIP(_ bool) func(http.Handler) http.Handler {
	var trusted []*net.IPNet
	for _, raw := range strings.Split(os.Getenv("TRUSTED_PROXY_CIDRS"), ",") {
		if _, network, err := net.ParseCIDR(strings.TrimSpace(raw)); err == nil {
			trusted = append(trusted, network)
		}
	}
	isTrusted := func(ip net.IP) bool {
		for _, network := range trusted {
			if network.Contains(ip) {
				return true
			}
		}
		return false
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			peer := net.ParseIP(host)
			if isTrusted(peer) {
				forwarded := r.Header.Get("X-Forwarded-For")
				if forwarded == "" {
					forwarded = r.Header.Get("X-Real-IP")
				}
				var chain []net.IP
				for _, part := range strings.Split(forwarded, ",") {
					ip := parseSingleIP(part)
					if ip == nil {
						chain = nil
						break
					}
					chain = append(chain, ip)
				}
				// Walk from the socket peer toward the client; a client cannot seed
				// an address to the left of the first untrusted hop.
				for i := len(chain) - 1; i >= 0 && isTrusted(peer); i-- {
					peer = chain[i]
				}
				if len(chain) > 0 {
					r.RemoteAddr = replaceRemoteIP(r.RemoteAddr, peer.String())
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
