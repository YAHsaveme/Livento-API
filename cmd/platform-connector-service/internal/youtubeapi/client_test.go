package youtubeapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListActiveBroadcastsUsesOwnedActiveFilterAndBearerToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/youtube/v3/liveBroadcasts" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer access-secret" {
			t.Fatalf("authorization header was not set")
		}
		query := r.URL.Query()
		if query.Get("broadcastStatus") != "active" || query.Get("broadcastType") != "all" || query.Get("mine") != "true" {
			t.Fatalf("active broadcast query = %v", query)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"broadcast-1","snippet":{"title":"Livento Live","liveChatId":"chat-1","publishedAt":"2026-08-23T10:00:00Z"}},{"id":"without-chat","snippet":{}}]}`))
	}))
	defer server.Close()

	client := mustClient(t, server.URL+"/youtube/v3", server.Client())
	broadcasts, err := client.ListActiveBroadcasts(context.Background(), "access-secret")
	if err != nil {
		t.Fatalf("ListActiveBroadcasts() error = %v", err)
	}
	if len(broadcasts) != 1 || broadcasts[0].ID != "broadcast-1" || broadcasts[0].LiveChatID != "chat-1" {
		t.Fatalf("broadcasts = %#v", broadcasts)
	}
}

func TestListLiveChatMessagesParsesCursorIntervalAndSafeFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("liveChatId") != "chat-1" || query.Get("pageToken") != "cursor-1" {
			t.Fatalf("chat query = %v", query)
		}
		if query.Get("part") != "id,snippet,authorDetails" || query.Get("maxResults") != "200" {
			t.Fatalf("part/max query = %v", query)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{
			"nextPageToken":"cursor-2","pollingIntervalMillis":2500,
			"items":[{"id":"message-1","snippet":{"type":"textMessageEvent","liveChatId":"chat-1","publishedAt":"2026-08-23T10:00:01Z","hasDisplayContent":true,"displayMessage":"Giá bao nhiêu?","textMessageDetails":{"messageText":"Giá bao nhiêu?"}},"authorDetails":{"channelId":"viewer-1","displayName":"Mai","profileImageUrl":"https://yt.example/avatar","isChatSponsor":true}}]
		}`))
	}))
	defer server.Close()

	client := mustClient(t, server.URL, server.Client())
	page, err := client.ListLiveChatMessages(context.Background(), "token", "chat-1", "cursor-1")
	if err != nil {
		t.Fatalf("ListLiveChatMessages() error = %v", err)
	}
	if page.NextPageToken != "cursor-2" || page.PollingInterval != 2500*time.Millisecond || len(page.Messages) != 1 {
		t.Fatalf("page = %#v", page)
	}
	message := page.Messages[0]
	if message.ID != "message-1" || message.Text() != "Giá bao nhiêu?" || message.AuthorChannelID != "viewer-1" || !message.IsChatSponsor {
		t.Fatalf("message = %#v", message)
	}
}

func TestListLiveChatMessagesReturnsSanitizedProviderErrorAndRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"token access-secret rejected","errors":[{"reason":"rateLimitExceeded"}]}}`))
	}))
	defer server.Close()

	client := mustClient(t, server.URL, server.Client())
	_, err := client.ListLiveChatMessages(context.Background(), "access-secret", "chat-1", "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %T %v", err, err)
	}
	if apiErr.StatusCode != http.StatusForbidden || apiErr.Reason != "rateLimitExceeded" || apiErr.RetryAfter != 7*time.Second {
		t.Fatalf("api error = %#v", apiErr)
	}
	if strings.Contains(err.Error(), "access-secret") {
		t.Fatal("provider error leaked response message/token")
	}
}

func TestClientRejectsUnsafeEndpointAndMissingToken(t *testing.T) {
	if _, err := NewClient(Config{BaseURL: "http://provider.example"}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("unsafe endpoint error = %v", err)
	}
	if _, err := NewClient(Config{BaseURL: "https://token-exfil.example/youtube/v3"}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("untrusted HTTPS host error = %v", err)
	}
	client := mustClient(t, "https://www.googleapis.com/youtube/v3", nil)
	if _, err := client.ListActiveBroadcasts(context.Background(), ""); !errors.Is(err, ErrAccessTokenRequired) {
		t.Fatalf("missing token error = %v", err)
	}
}

func mustClient(t *testing.T, baseURL string, httpClient *http.Client) *Client {
	t.Helper()
	client, err := NewClient(Config{BaseURL: baseURL, HTTPClient: httpClient})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	return client
}
