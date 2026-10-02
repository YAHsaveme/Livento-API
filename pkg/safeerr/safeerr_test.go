package safeerr

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// Secrets are built at run time: no key-shaped literal in the source.
var (
	key      = strings.Repeat("kq9z", 8)                                      // 32 characters
	shortKey = strings.Join([]string{"abc", "123", "XYZ", "987"}, "")         // 12 characters: shorter than any opaque-run threshold
	b64Key   = base64.StdEncoding.EncodeToString([]byte("stream-key-secret")) // base64-looking
)

func jsonEsc(s string) string { // every character as \u00XX
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String()
}

func TestRedactEncodedAndShapedSecrets(t *testing.T) {
	dest := "rtmps://live-api-s.facebook.com:443/rtmp/" + key + "?s_bl=1&a=" + key
	cases := map[string]struct{ in, secret string }{
		"plain url":               {"egress failed: " + dest, key},
		"quoted url":              {`twirp error: output "` + dest + `" rejected`, key},
		"bare host path":          {"dial live-api-s.facebook.com:443/rtmp/" + key + " refused", key},
		"percent encoded url":     {"stop failed " + url.QueryEscape(dest), key},
		"double percent encoded":  {"stop failed " + url.QueryEscape(url.QueryEscape(dest)), key},
		"triple percent encoded":  {"x " + url.QueryEscape(url.QueryEscape(url.QueryEscape(dest))), key},
		"json escaped slashes":    {`{"url":"rtmps:\/\/live-api-s.facebook.com:443\/rtmp\/` + key + `"}`, key},
		"json u-escaped url":      {`{"u":"` + jsonEsc(dest) + `"}`, key},
		"key= long":               {"bad request key=" + key, key},
		"key= short":              {"bad request key=" + shortKey, shortKey},
		"key%3D short":            {"bad request key%3D" + shortKey, shortKey},
		"key%253D double":         {"bad request key%253D" + shortKey, shortKey},
		"token= short":            {"token=" + shortKey + " rejected", shortKey},
		"secret: short":           {"secret: " + shortKey, shortKey},
		"password=":               {"password=" + shortKey, shortKey},
		"authorization header":    {"Authorization: Bearer " + shortKey, shortKey},
		"bearer alone":            {"got Bearer " + b64Key + " from peer", b64Key},
		"basic":                   {"Authorization: Basic " + b64Key, b64Key},
		"json stream_key":         {`{"stream_key":"` + shortKey + `"}`, shortKey},
		"json stream-key":         {`{"stream-key":"` + shortKey + `"}`, shortKey},
		"json streamKey":          {`{"streamKey":"` + shortKey + `"}`, shortKey},
		"json STREAM_KEY":         {`{"STREAM_KEY":"` + shortKey + `"}`, shortKey},
		"json stream u005f key":   {`{"stream_key":"` + shortKey + `"}`, shortKey},
		"json escaped quotes":     {`{\"stream_key\":\"` + shortKey + `\"}`, shortKey},
		"secure_stream_url":       {`{"secure_stream_url":"` + shortKey + `"}`, shortKey},
		"stream_url plain":        {"stream_url=" + shortKey, shortKey},
		"a= param":                {"retry a=" + shortKey, shortKey},
		"s_bl= param":             {"s_bl=" + shortKey, shortKey},
		"api key spaced":          {"api key: " + shortKey, shortKey},
		"x-api-key":               {"X-Api-Key: " + shortKey, shortKey},
		"client_secret":           {"client_secret=" + shortKey, shortKey},
		"fullwidth equals":        {"key＝" + shortKey, shortKey},
		"fullwidth colon":         {"stream_key：" + shortKey, shortKey},
		"fullwidth letters":       {"ｋｅｙ=" + shortKey, shortKey},
		"unicode dash separator":  {"stream‐key=" + shortKey, shortKey},
		"fullwidth underscore":    {"stream＿key=" + shortKey, shortKey},
		"userinfo url":            {"http://user:" + shortKey + "@host.example/p", shortKey},
		"base64 long opaque":      {"leaked " + strings.Repeat("QUJD", 10), strings.Repeat("QUJD", 10)},
		"mixed short opaque":      {"leaked Ab3dEf6hIj9lMn1P here", "Ab3dEf6hIj9lMn1P"},
		"key then another key":    {"key= token: " + shortKey, shortKey},
		"bearer then bearer":      {"Bearer  Bearer " + shortKey, shortKey},
		"mixed case key name":     {"StReAm_KeY=" + shortKey, shortKey},
		"percent encoded colon":   {"stream_key%3A" + shortKey, shortKey},
		"percent encoded quote":   {`{"stream_key"%3A"` + shortKey + `"}`, shortKey},
		"u-escaped equals":        {`stream_key=` + shortKey, shortKey},
		"u-escaped key name":      {`key=` + shortKey, shortKey},
		"percent encoded keyname": {"%6bey=" + shortKey, shortKey},
	}
	for name, c := range cases {
		out := Redact(c.in, 0)
		if strings.Contains(out, c.secret) || strings.Contains(out, "rtmps://") || strings.Contains(out, "live-api-s") || strings.Contains(out, "user:") {
			t.Errorf("%s: not redacted: %q -> %q", name, c.in, out)
		}
	}
}

// A secret near the cut must not be split into an unredacted fragment: truncation happens after redaction.
func TestRedactTruncationCannotLeakAFragment(t *testing.T) {
	for pad := 0; pad < 60; pad++ {
		in := strings.Repeat("x ", pad) + "token=" + key + " tail"
		for _, max := range []int{10, 20, 30, 40, 64} {
			out := Redact(in, max)
			for n := 6; n <= len(key); n++ {
				if strings.Contains(out, key[:n]) {
					t.Fatalf("pad=%d max=%d: fragment %q survived in %q", pad, max, key[:n], out)
				}
			}
		}
	}
}

func TestRedactKeepsPlainMessagesAndBoundsLength(t *testing.T) {
	for _, plain := range []string{"livekit unavailable", "egress not found", "context deadline exceeded", "invalid stream status transition"} {
		if got := Redact(plain, 0); got != plain {
			t.Fatalf("%q became %q", plain, got)
		}
	}
	if got := Redact(strings.Repeat("é ", 500), 10); len([]rune(got)) != 10 {
		t.Fatalf("len = %d", len([]rune(got)))
	}
	if Detail(nil) != "" || Detail(errors.New("x")) != "x" {
		t.Fatal("Detail")
	}
}

func TestClassOfTextKeepsNothingOfTheText(t *testing.T) {
	for in, want := range map[string]string{
		"":                                    "",
		"request timed out":                   "timeout",
		"egress not found":                    "not_found",
		"permission denied for " + key:        "provider_rejected",
		"service unavailable key=" + key:      "provider_unavailable",
		"something odd " + key:                "unknown",
		"key%3D" + shortKey + " connection x": "provider_unavailable",
	} {
		got := ClassOfText(in)
		if got != want || strings.Contains(got, key) || strings.Contains(got, shortKey) {
			t.Errorf("ClassOfText(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzRedactNeverLeaksTheEmbeddedKey(f *testing.F) {
	for _, seed := range []string{"key=", "stream_key:", `"token":"`, "rtmps://h/", "Bearer ", "a=", "%3D", `=`} {
		f.Add(seed, "ZqXv7Wk3Jm9Rt2")
	}
	f.Fuzz(func(t *testing.T, prefix, secret string) {
		secret = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, secret)
		if len(secret) < 8 || strings.Contains(Redact(prefix, 0)+prefix, secret) {
			t.Skip()
		}
		for _, wrapped := range []string{
			"key=" + secret, "token: " + secret, `{"stream_key":"` + secret + `"}`, "key%3D" + secret,
			url.QueryEscape("rtmps://h.example/rtmp/" + secret), "Bearer " + secret,
		} {
			if out := Redact(prefix+" "+wrapped, 0); strings.Contains(out, secret) {
				t.Fatalf("secret %q survived in %q (input %q)", secret, out, wrapped)
			}
		}
	})
}
