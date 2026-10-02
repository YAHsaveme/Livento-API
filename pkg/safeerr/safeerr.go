// Package safeerr keeps provider error text out of durable rows, logs and API responses.
//
// Provider errors (LiveKit, Facebook, internal HTTP peers) can echo the request that failed, and a
// request that failed while starting an egress carries the RTMPS destination, i.e. the stream key.
// Redact removes every URL-like token and every credential-shaped segment; callers persist or log
// Redact(err.Error()) or a stable class, never the raw error.
package safeerr

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const placeholder = "[redacted]"

var (
	// scheme://anything up to whitespace or a closing quote/bracket.
	urlToken = regexp.MustCompile(`(?i)[a-z][a-z0-9+.\-]*://[^\s"'<>)\]}]*`)
	// host[:port]/path without a scheme, and //host/path.
	bareURL = regexp.MustCompile(`(?i)(?:\b[a-z0-9][a-z0-9\-]*(?:\.[a-z0-9\-]+)+(?::\d+)?/[^\s"'<>)\]}]+|//[^\s"'<>)\]}]+)`)
	// key=value, key: value and "key":"value" for credential-shaped names (and the one-letter Facebook
	// ingest parameters a and s_bl / s_sc / s_sw / s_vt when they appear outside a URL).
	credParam = regexp.MustCompile(`(?i)\b(stream[_-]?key|streamkey|secret[_-]?stream[_-]?url|key|token|access[_-]?token|secret|password|passwd|pwd|auth|authorization|bearer|signature|sig|a|s_bl|s_sc|s_sw|s_vt|s_vv|s_ps|s_tr)(["']?\s*[=:]\s*["']?)[^\s&"',;)\]}]+`)
	bearer    = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	// A long opaque run (stream keys, tokens, ids with no spaces).
	opaque = regexp.MustCompile(`[A-Za-z0-9_\-+/=.]{24,}`)
)

// Redact returns s with URLs, credential-shaped parameters and long opaque tokens replaced,
// truncated on a rune boundary to max runes (max <= 0 means 200).
func Redact(s string, max int) string {
	if max <= 0 {
		max = 200
	}
	s = strings.ToValidUTF8(s, "")
	s = urlToken.ReplaceAllString(s, "[redacted-url]")
	s = bearer.ReplaceAllString(s, "bearer "+placeholder)
	s = credParam.ReplaceAllString(s, "${1}=[redacted]")
	s = bareURL.ReplaceAllString(s, "[redacted-url]")
	s = opaque.ReplaceAllString(s, placeholder)
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// Detail is the bounded, redacted text of err ("" for nil).
func Detail(err error) string {
	if err == nil {
		return ""
	}
	return Redact(err.Error(), 200)
}
