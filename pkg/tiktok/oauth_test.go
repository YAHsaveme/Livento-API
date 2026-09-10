package tiktok

import (
	"net/url"
	"strings"
	"testing"
)

func TestBuildAuthorizationURL(t *testing.T) {
	client := NewClient("client-key", "secret")
	client.ConfigureOAuth("https://example.com/callback", []string{"video.publish", "user.info.basic", "video.publish"}, "")

	disableAutoAuth := true
	rawURL, err := client.BuildAuthorizationURL(AuthorizationURLRequest{
		State:           "signed-state",
		DisableAutoAuth: &disableAutoAuth,
	})
	if err != nil {
		t.Fatalf("BuildAuthorizationURL() error = %v", err)
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("authorization URL is invalid: %v", err)
	}
	values := parsed.Query()
	if parsed.String() == "" || !strings.HasPrefix(rawURL, DefaultAuthorizationURL) {
		t.Fatalf("authorization URL = %q, want TikTok URL", rawURL)
	}
	if values.Get("client_key") != "client-key" {
		t.Fatalf("client_key = %q", values.Get("client_key"))
	}
	if values.Get("response_type") != "code" {
		t.Fatalf("response_type = %q", values.Get("response_type"))
	}
	if values.Get("redirect_uri") != "https://example.com/callback" {
		t.Fatalf("redirect_uri = %q", values.Get("redirect_uri"))
	}
	if values.Get("state") != "signed-state" {
		t.Fatalf("state = %q", values.Get("state"))
	}
	if values.Get("scope") != "user.info.basic,video.publish" {
		t.Fatalf("scope = %q", values.Get("scope"))
	}
	if values.Get("disable_auto_auth") != "1" {
		t.Fatalf("disable_auto_auth = %q", values.Get("disable_auto_auth"))
	}
}

func TestBuildAuthorizationURLRequiresState(t *testing.T) {
	client := NewClient("client-key", "secret")
	client.RedirectURI = "https://example.com/callback"

	if _, err := client.BuildAuthorizationURL(AuthorizationURLRequest{}); err == nil {
		t.Fatal("BuildAuthorizationURL() error = nil, want state validation error")
	}
}
