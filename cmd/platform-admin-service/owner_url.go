package main

import (
	"errors"
	"net/url"
	"strings"
)

// Owner credentials are sent only to the owning service's canonical private
// origin in production. Development permits origin-only local test servers.
func normalizeOwnerBaseURL(raw, owner string, production bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || u.Opaque != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("invalid owning service origin")
	}
	canonical := ""
	switch owner {
	case "customer-profile", "support-command", "media-orders":
		canonical = "http://customer-service:8012"
	case "stream-admin":
		canonical = "http://stream-service:8004"
	case "runtime-tts-admin":
		canonical = "http://10.10.0.2:8800"
	case "customer-state":
		canonical = "http://auth-service:8001"
	default:
		return "", errors.New("unknown owning service")
	}
	if production && raw != canonical && raw != canonical+"/" {
		return "", errors.New("owning service requires its canonical internal origin")
	}
	u.Path = ""
	return u.String(), nil
}
