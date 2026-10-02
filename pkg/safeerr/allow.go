package safeerr

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Allowlists for every field of a provider object that reaches a response, a ledger or audit row, or a
// non-debug log. Redaction is a second line of defence; these functions never pass provider text
// through: the output is a member of a fixed set, a value matching a strict shape, or a bounded
// derivation (host only) of the input.

// Classes is the fixed set of error classes (ClassOfText and the stream-service mappings emit only
// these).
var Classes = map[string]bool{"provider_unavailable": true, "provider_rejected": true, "timeout": true, "not_found": true, "unknown": true}

// ClassOnly returns s when it is a known class, "" for empty, and "unknown" for anything else.
func ClassOnly(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case Classes[s]:
		return s
	}
	return "unknown"
}

var (
	statusShape = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,39}$`)
	healthShape = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)
	hostShape   = regexp.MustCompile(`^[a-z0-9]([a-z0-9\-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9\-]{0,61}[a-z0-9])?){0,10}$`)
	codeShape   = regexp.MustCompile(`^[A-Za-z0-9_:.\-]{0,80}$`)
	extShape    = regexp.MustCompile(`^\.(mp4|mov|webm|mkv|m3u8|ts|m4a|mp3|ogg|json|jpg|jpeg|png)$`)
)

// StatusEnum is a provider status such as LIVE_NOW: UPPER_SNAKE up to 40 characters, else UNKNOWN
// ("" stays empty).
func StatusEnum(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case statusShape.MatchString(s):
		return s
	}
	return "UNKNOWN"
}

// HealthEnum is a provider health word such as good: lower_snake up to 24 characters, else unknown.
func HealthEnum(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case healthShape.MatchString(s):
		return s
	}
	return "unknown"
}

// Code is a stable machine code (a blocker class, an upstream error code): the strict character set up
// to 80 characters, else "invalid".
func Code(s string) string {
	if codeShape.MatchString(s) {
		return s
	}
	return "invalid"
}

// HostOnlyLocation reduces a URL-like provider value to scheme://host[:port] (+ "/…" when a path
// existed). Only rtmp, rtmps, http, https, s3, gs and srt are accepted, the host must be a plain DNS
// name, user info, query, fragment and path are dropped; anything else becomes "[redacted]".
func HostOnlyLocation(raw string) string {
	raw = strings.TrimSpace(Normalize(raw))
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	switch strings.ToLower(u.Scheme) {
	case "rtmp", "rtmps", "http", "https", "s3", "gs", "srt":
	default:
		return "[redacted]"
	}
	host := strings.ToLower(u.Hostname())
	if !hostShape.MatchString(host) {
		return "[redacted]"
	}
	out := strings.ToLower(u.Scheme) + "://" + host
	if p := u.Port(); p != "" {
		if len(p) > 5 || strings.Trim(p, "0123456789") != "" {
			return "[redacted]"
		}
		out += ":" + p
	}
	if u.Path != "" && u.Path != "/" {
		out += "/…"
	}
	return out
}

// SafeFilename emits "recording" plus the extension when the extension is on the allowlist, else "file".
// The provider-supplied base name is never emitted.
func SafeFilename(raw string) string {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(Normalize(raw))))
	if extShape.MatchString(ext) {
		return "recording" + ext
	}
	return "file"
}
