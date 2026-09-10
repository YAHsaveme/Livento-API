package twitchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClientCreatesExactChatSubscriptionAndReusesAppToken(t *testing.T) {
	var tokenCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			tokenCalls.Add(1)
			if err := r.ParseForm(); err != nil || r.Form.Get("client_secret") != "client-secret" || r.Form.Get("grant_type") != "client_credentials" {
				t.Fatalf("unexpected token request: form=%v err=%v", r.Form, err)
			}
			_, _ = w.Write([]byte(`{"access_token":"app-token","expires_in":3600}`))
		case "/helix/eventsub/subscriptions":
			if r.Header.Get("Authorization") != "Bearer app-token" || r.Header.Get("Client-Id") != "client-id" {
				t.Fatalf("missing Twitch authentication headers")
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			condition := payload["condition"].(map[string]any)
			transport := payload["transport"].(map[string]any)
			if payload["type"] != chatMessageType || condition["broadcaster_user_id"] != "broadcaster-1" || condition["user_id"] != "bot-1" {
				t.Fatalf("unexpected EventSub condition: %#v", payload)
			}
			if transport["secret"] != "eventsub-secret" || transport["callback"] != "https://api.livento.me/api/v1/webhook/twitch" {
				t.Fatalf("unexpected EventSub transport: %#v", transport)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"webhook_callback_verification_pending","type":"channel.chat.message","version":"1"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{
		ClientID: "client-id", ClientSecret: "client-secret", EventSubSecret: "eventsub-secret",
		CallbackURL: "https://api.livento.me/api/v1/webhook/twitch", BotUserID: "bot-1",
		HelixBaseURL: server.URL + "/helix", TokenURL: server.URL + "/oauth2/token", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		subscription, err := client.CreateChatSubscription(context.Background(), "broadcaster-1")
		if err != nil {
			t.Fatal(err)
		}
		if subscription.ID != "sub-1" || subscription.Type != chatMessageType {
			t.Fatalf("unexpected subscription: %+v", subscription)
		}
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token calls = %d, want 1", tokenCalls.Load())
	}
}

func TestClientRejectsUnsafeCallbackAndShortSecret(t *testing.T) {
	_, err := NewClient(Config{
		ClientID: "client-id", ClientSecret: "client-secret", EventSubSecret: "short",
		CallbackURL: "http://api.livento.me/webhook/twitch",
	})
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("NewClient() error = %v", err)
	}
}
