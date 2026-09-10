package tiktok

import (
	"net/url"
	"strings"
	"testing"
)

func TestBuildLiveEmbedURL(t *testing.T) {
	autoplay := false
	rawURL, err := BuildLiveEmbedURL(LiveEmbedOptions{
		Username:    "@creatoracademy",
		EmbedDomain: "livento.vn",
		Autoplay:    &autoplay,
	})
	if err != nil {
		t.Fatalf("BuildLiveEmbedURL() error = %v", err)
	}
	if !strings.HasPrefix(rawURL, "https://www.tiktok.com/embed/live/@creatoracademy") {
		t.Fatalf("embed URL = %q", rawURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("embed URL invalid: %v", err)
	}
	if parsed.Query().Get("embed_domain") != "livento.vn" {
		t.Fatalf("embed_domain = %q", parsed.Query().Get("embed_domain"))
	}
	if parsed.Query().Get("autoplay") != "0" {
		t.Fatalf("autoplay = %q", parsed.Query().Get("autoplay"))
	}
}

func TestBuildRTMPURL(t *testing.T) {
	got, err := BuildRTMPURL("rtmps://live.tiktok.com/live", "abc123")
	if err != nil {
		t.Fatalf("BuildRTMPURL() error = %v", err)
	}
	if got != "rtmps://live.tiktok.com/live/abc123" {
		t.Fatalf("RTMP URL = %q", got)
	}
}

func TestValidateRTMPURLRejectsHTTP(t *testing.T) {
	if err := ValidateRTMPURL("https://example.com/live/key"); err == nil {
		t.Fatal("ValidateRTMPURL() error = nil, want scheme validation")
	}
}
