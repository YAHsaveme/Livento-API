package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLiveAvatarClientLifecycleUsesCorrectAuthentication(t *testing.T) {
	t.Parallel()
	const (
		apiKey       = "test-liveavatar-key"
		sessionToken = "short-lived-session-token"
	)
	var calls []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sessions/token":
			if r.Header.Get("X-API-KEY") != apiKey || r.Header.Get("Authorization") != "" {
				t.Errorf("token endpoint used incorrect authentication")
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode token request: %v", err)
			}
			if body["mode"] != "LITE" || body["is_sandbox"] != true {
				t.Errorf("unexpected token request: %#v", body)
			}
			_, _ = w.Write([]byte(`{"data":{"session_token":"short-lived-session-token"}}`))
		case "/v1/sessions/start":
			if r.Header.Get("Authorization") != "Bearer "+sessionToken || r.Header.Get("X-API-KEY") != "" {
				t.Errorf("start endpoint used incorrect authentication")
			}
			_, _ = w.Write([]byte(`{"data":{
				"session_id":"provider-session",
				"livekit_url":"wss://room.livekit.cloud",
				"livekit_client_token":"viewer-token",
				"livekit_agent_token":"agent-token",
				"max_session_duration":60,
				"ws_url":"wss://events.liveavatar.com/session"
			}}`))
		case "/v1/sessions/stop":
			if r.Header.Get("X-API-KEY") != apiKey || r.Header.Get("Authorization") != "" {
				t.Errorf("stop endpoint used incorrect authentication")
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode stop request: %v", err)
			}
			if body["session_id"] != "provider-session" || body["reason"] != "USER_CLOSED" {
				t.Errorf("unexpected stop request: %#v", body)
			}
			_, _ = w.Write([]byte(`{"code":1000,"data":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewLiveAvatarClient(LiveAvatarClientOptions{
		BaseURL:    server.URL,
		APIKey:     apiKey,
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	token, err := client.CreateSessionToken(context.Background(), LiveAvatarProviderSessionRequest{
		AvatarID: "sandbox-avatar",
		Sandbox:  true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	started, err := client.StartSession(context.Background(), token)
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	if started.SessionID != "provider-session" || started.LiveKitClientToken != "viewer-token" {
		t.Fatalf("unexpected start result: %#v", started)
	}
	if err := client.StopSession(context.Background(), started.SessionID, "USER_CLOSED"); err != nil {
		t.Fatalf("stop session: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 provider calls, got %d", len(calls))
	}
}

func TestLiveAvatarClientRejectsNonTLSRemoteEndpoint(t *testing.T) {
	t.Parallel()
	if _, err := NewLiveAvatarClient(LiveAvatarClientOptions{
		BaseURL: "http://provider.example/v1",
		APIKey:  "test-key",
	}); err == nil {
		t.Fatal("expected non-TLS remote provider URL to be rejected")
	}
}
