package usecase

import (
	"context"
	"net/url"
	"testing"
)

func TestRuntimeControlEventBridgeBuildsServerSideWebSocketURL(t *testing.T) {
	bridge := NewRuntimeControlEventBridge(context.Background(), nil, RuntimeControlEventBridgeOptions{
		BaseURL:     "https://runtime.example.test/api/v1/",
		ViewerToken: "viewer token/secret",
	})

	got, err := bridge.controlWebSocketURL("runtime/session 1")
	if err != nil {
		t.Fatalf("controlWebSocketURL() error = %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if parsed.Scheme != "wss" || parsed.Host != "runtime.example.test" {
		t.Fatalf("endpoint = %s, want wss://runtime.example.test", got)
	}
	if parsed.Path != "/api/v1/ws/control/runtime%2Fsession%201" {
		t.Fatalf("path = %q, want escaped runtime session path", parsed.Path)
	}
	if parsed.Query().Get("token") != "viewer token/secret" {
		t.Fatal("viewer token was not carried only in the server-side query")
	}
}

func TestNormalizeRuntimeEventType(t *testing.T) {
	tests := []struct {
		input map[string]any
		want  string
	}{
		{input: nil, want: "ai.runtime.event"},
		{input: map[string]any{"type": "control.connected"}, want: "ai.runtime.control.connected"},
		{input: map[string]any{"type": "TTS ready!"}, want: "ai.runtime.tts-ready"},
	}
	for _, test := range tests {
		if got := normalizeRuntimeEventType(test.input); got != test.want {
			t.Fatalf("normalizeRuntimeEventType(%#v) = %q, want %q", test.input, got, test.want)
		}
	}
}
