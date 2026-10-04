// Package safeerr keeps provider error text out of durable rows, logs and API responses.
//
// Provider errors (LiveKit, Facebook, internal HTTP peers) can echo the request that failed, and a
// request that failed while starting an egress carries the RTMPS destination, i.e. the stream key.
//
// Defence in depth:
//  1. PUBLIC and DURABLE boundaries (ledger columns, API responses, returned egress objects) carry a
//     stable class only (ClassOfText / the callers' own class mapping), never free provider text.
//  2. Where bounded detail is still wanted (logs), Redact removes secrets. It first normalises
//     percent escapes up to a bound, JSON escapes, fullwidth and dash look-alikes, and invisible
//     formatting. If that changes text containing a secret-shaped value, the entire detail is
//     suppressed: decoding may introduce delimiters within a single raw credential. Key names are
//     matched case-insensitively with any separator
//     and the value is removed whatever its length.
package safeerr

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const placeholder = "[redacted]"

// credential-shaped names: any identifier that ends in one of these words (stream_key, streamKey,
// client-secret, x.api.key, secure_stream_url, stream_url ...), any separator between the words.
const sep = `[_\-.\s]?`

var (
	// scheme://anything up to whitespace or a closing quote/bracket.
	urlToken = regexp.MustCompile(`(?i)[a-z][a-z0-9+.\-]*:(?:\\?/){2}[^\s"'<>)\]}\\]*`)
	// host[:port]/path without a scheme, and //host/path.
	bareURL = regexp.MustCompile(`(?i)(?:\b[a-z0-9][a-z0-9\-]*(?:\.[a-z0-9\-]+)+(?::\d+)?/[^\s"'<>)\]}\\]+|//[^\s"'<>)\]}\\]+)`)
	// <name> [quote] (= | : | %3D) [quote] <value>, value of any length.
	credName  = `([a-z0-9_.\-]*(?:stream` + sep + `key|stream` + sep + `url|secure` + sep + `stream` + sep + `url|api` + sep + `key|access` + sep + `token|key|token|secret|passw(?:or)?d|pwd|authorization|auth|signature|sig|credential|cookie|session` + sep + `id))`
	credParam = regexp.MustCompile(`(?i)` + credName + `[\\"'\s]*(?:=|:|%3d)[\\"'\s]*[^\s&"',;)\]}\\]+`)
	// whitespace after the separator is collapsed first, so a value cannot hide behind a space or
	// behind another key name ("key= token: x").
	credCollapse = regexp.MustCompile(`(?i)` + credName + `([\\"'\s]*(?:=|:|%3d))\s+`)
	// one-letter / short Facebook ingest parameters, only in key=value form.
	shortParam = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(a|s_[a-z]{1,3})=[^\s&"',;)\]}\\]+`)
	bearer     = regexp.MustCompile(`(?i)\b(bearer|basic)(?:\s+(?:bearer|basic))*\s+[^\s"',;)\]}\\]+`)
	// A long opaque run (stream keys, tokens, ids with no spaces).
	opaque = regexp.MustCompile(`[A-Za-z0-9_\-+/=.]{16,}`)
	hexEsc = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)
	pct    = regexp.MustCompile(`%([0-9a-fA-F]{2})`)
)

// Redact returns s with URLs, credential-shaped parameters and opaque tokens replaced, truncated on a
// rune boundary AFTER redaction to max runes (max <= 0 means 200), so no secret can be split by the
// cut. Encoded wrappers are normalised before matching credential values.
func Redact(s string, max int) string {
	if max <= 0 {
		max = 200
	}
	s = strings.ToValidUTF8(s, "")
	normalized := Normalize(s)
	redacted := redactOnce(normalized)
	if normalized != s && redacted != normalized {
		// Neither representation safely describes the original value extent:
		// escaped whitespace can split a value, and removing formatting can join
		// a suffix after a raw-pass placeholder. Debug detail may be suppressed;
		// public/durable boundaries use only the separate stable error class.
		s = placeholder
	} else {
		s = redactOnce(Normalize(redactOnce(s)))
	}
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func redactOnce(s string) string {
	s = urlToken.ReplaceAllString(s, "[redacted-url]")
	s = credCollapse.ReplaceAllString(s, "${1}${2}")
	s = bearer.ReplaceAllString(s, "${1} "+placeholder)
	s = credParam.ReplaceAllString(s, "${1}=[redacted]")
	s = shortParam.ReplaceAllString(s, "${1}${2}=[redacted]")
	s = bareURL.ReplaceAllString(s, "[redacted-url]")
	s = opaque.ReplaceAllStringFunc(s, func(m string) string {
		if len(m) >= 24 || mixedToken(m) {
			return placeholder
		}
		return m
	})
	// the second pass re-matches an earlier placeholder as a value; keep the output stable
	return strings.ReplaceAll(s, "[redacted]]", "[redacted]")
}

// mixedToken: 16..23 characters with a digit and both letter cases look like a key, not a word.
func mixedToken(s string) bool {
	var digit, upper, lower bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		}
	}
	return digit && upper && lower
}

// Normalize decodes the common wrappers of a secret: percent escapes (repeatedly, so double encoding
// is undone, bounded), JSON \uXXXX, \/ and \" escapes, and fullwidth or dash look-alikes of ASCII
// punctuation.
func Normalize(s string) string {
	for i := 0; i < 6; i++ {
		next := lookalikes(unescapeJSON(pctDecode(s)))
		if next == s {
			break
		}
		s = next
	}
	return s
}

func pctDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	return pct.ReplaceAllStringFunc(s, func(m string) string {
		v, err := strconv.ParseUint(m[1:], 16, 8)
		if err != nil {
			return m
		}
		return string([]byte{byte(v)})
	})
}

func unescapeJSON(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	s = hexEsc.ReplaceAllStringFunc(s, func(m string) string {
		v, err := strconv.ParseUint(m[2:], 16, 32)
		if err != nil {
			return m
		}
		return string(rune(v))
	})
	return strings.NewReplacer(`\/`, `/`, `\"`, `"`, `\\`, `\`, `\n`, " ", `\t`, " ", `\r`, " ").Replace(s)
}

func lookalikes(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			// Invisible formatting is not a value delimiter. Joining the visible
			// fragments lets the following redaction pass remove the entire value.
			return -1
		case r >= 0xFF01 && r <= 0xFF5E: // fullwidth ASCII
			return r - 0xFEE0
		case r >= 0x2010 && r <= 0x2015, r == 0x2212, r == 0xFE63:
			return '-'
		case r == 0x2017, r == 0xFF3F, r == 0xFE4D, r == 0xFE4E, r == 0xFE4F:
			return '_'
		case r == 0xFE66, r == 0x207C, r == 0x208C:
			return '='
		case r == 0xA0, r == 0x2000:
			return ' '
		}
		return r
	}, s)
}

// Detail is the bounded, redacted text of err ("" for nil). Use it for debug logs only: durable rows
// and responses carry a class (ClassOfText), not provider text.
func Detail(err error) string {
	if err == nil {
		return ""
	}
	return Redact(err.Error(), 200)
}

// ClassOfText maps free provider text to a stable class without keeping any of it: timeout,
// not_found, provider_rejected, provider_unavailable or unknown ("" for empty text).
func ClassOfText(text string) string {
	t := strings.ToLower(strings.TrimSpace(Normalize(text)))
	switch {
	case t == "":
		return ""
	case strings.Contains(t, "timeout"), strings.Contains(t, "timed out"), strings.Contains(t, "deadline"):
		return "timeout"
	case strings.Contains(t, "not found"), strings.Contains(t, "not_found"), strings.Contains(t, "no such"):
		return "not_found"
	case strings.Contains(t, "invalid"), strings.Contains(t, "denied"), strings.Contains(t, "unauthor"),
		strings.Contains(t, "forbidden"), strings.Contains(t, "rejected"), strings.Contains(t, "permission"),
		strings.Contains(t, "bad request"), strings.Contains(t, "already"), strings.Contains(t, "precondition"):
		return "provider_rejected"
	case strings.Contains(t, "unavailable"), strings.Contains(t, "refused"), strings.Contains(t, "reset"),
		strings.Contains(t, "connection"), strings.Contains(t, "network"), strings.Contains(t, "eof"),
		strings.Contains(t, "internal"), strings.Contains(t, "failed"), strings.Contains(t, "error"):
		return "provider_unavailable"
	}
	return "unknown"
}
