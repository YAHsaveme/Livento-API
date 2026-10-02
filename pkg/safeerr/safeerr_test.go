package safeerr

import (
	"errors"
	"strings"
	"testing"
)

// Built at run time: no key-shaped literal in the source.
var key = strings.Repeat("kq9z", 8)

func TestRedactRemovesStreamDestinationAndKey(t *testing.T) {
	for _, in := range []string{
		"egress failed: rtmps://live-api-s.facebook.com:443/rtmp/" + key + "?s_bl=1&a=" + key,
		"twirp error invalid_argument: output url \"rtmps://live-api-s.facebook.com:443/rtmp/" + key + "\" rejected",
		"dial live-api-s.facebook.com:443/rtmp/" + key + " refused",
		"bad request key=" + key + " token=" + key,
		"Authorization: Bearer " + key,
		"opaque " + key + " segment",
		"{\"stream_key\":\"" + key + "\"}",
		"http://user:pw@host.example/path?a=" + key,
	} {
		out := Redact(in, 0)
		if strings.Contains(out, key) || strings.Contains(out, "rtmps://") || strings.Contains(out, "live-api-s") || strings.Contains(out, "user:pw") {
			t.Errorf("not redacted: %q -> %q", in, out)
		}
	}
}

func TestRedactKeepsPlainMessagesAndBoundsLength(t *testing.T) {
	if got := Redact("livekit unavailable", 0); got != "livekit unavailable" {
		t.Fatalf("got %q", got)
	}
	if got := Redact(strings.Repeat("é ", 500), 10); len([]rune(got)) != 10 {
		t.Fatalf("len = %d", len([]rune(got)))
	}
	if Detail(nil) != "" || Detail(errors.New("x")) != "x" {
		t.Fatal("Detail")
	}
}
