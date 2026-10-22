package http

import (
	"net/url"
	"path"
	"strings"
	"unicode"
)

func safeOAuthReturnPath(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "/studio"
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || strings.Contains(u.Path, "\\") || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return "/studio"
	}
	clean := path.Clean(u.Path)
	allowed := false
	for _, base := range []string{"/studio", "/tham-gia", "/thanh-toan"} {
		if clean == base || strings.HasPrefix(clean, base+"/") {
			allowed = true
		}
	}
	if !allowed {
		return "/studio"
	}
	return (&url.URL{Path: clean, RawQuery: u.RawQuery, Fragment: u.Fragment}).String()
}
