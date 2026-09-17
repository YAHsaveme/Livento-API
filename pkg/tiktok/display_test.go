package tiktok

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDisplayVideoRequestsAndExactNumbers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer scoped-token" || strings.Contains(r.URL.Query().Get("fields"), "embed_html") {
			t.Error("wrong Display transport")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch r.URL.Path {
		case "/v2/video/list/":
			if string(body["cursor"]) != "1789000000000" || string(body["max_count"]) != "20" {
				t.Error("invalid list request")
			}
		case "/v2/video/query/":
			if !strings.Contains(string(body["filters"]), `"7548876543210987654"`) {
				t.Error("query IDs not sent")
			}
		default:
			t.Error("wrong route")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"videos":[{"id":"7548876543210987654","view_count":9007199254740993}],"has_more":false},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	c := NewClient("key", "secret")
	c.BaseURL = server.URL
	c.HTTPClient = server.Client()
	page, err := c.ListVideos(context.Background(), "scoped-token", 1789000000000)
	if err != nil || page.Videos[0].ID != "7548876543210987654" || *page.Videos[0].ViewCount != 9007199254740993 || page.Videos[0].LikeCount != nil {
		t.Fatalf("invalid video precision: %+v %v", page, err)
	}
	if _, err := c.QueryVideos(context.Background(), "scoped-token", []string{"7548876543210987654"}); err != nil {
		t.Fatal(err)
	}
}
func TestDisplayRejectsFalseSuccessAndPaginationLoops(t *testing.T) {
	cases := []struct {
		name, body string
		httpCode   int
	}{
		{"status", `{"data":{"videos":[]},"error":{"code":"ok"}}`, 429},
		{"error", `{"data":{"videos":[]},"error":{"code":"scope_not_authorized"}}`, 200},
		{"missing envelope", `{}`, 200},
		{"cursor loop", `{"data":{"videos":[],"cursor":1000,"has_more":true},"error":{"code":"ok"}}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.httpCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			c := NewClient("key", "secret")
			c.BaseURL = server.URL
			c.HTTPClient = server.Client()
			if page, err := c.ListVideos(t.Context(), "token", 1000); err == nil || page != nil {
				t.Fatalf("invalid response accepted: %+v %v", page, err)
			}
		})
	}
}
func TestDisplayQueryRejectsUnrequestedVideo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"videos":[{"id":"999"}]},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	c := NewClient("key", "secret")
	c.BaseURL = server.URL
	c.HTTPClient = server.Client()
	if _, err := c.QueryVideos(t.Context(), "token", []string{"123"}); err == nil {
		t.Fatal("unrequested video accepted")
	}
}

func TestDisplayFirstPageOmitsOptionalCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, exists := body["cursor"]; exists {
			t.Error("initial page sent a custom timestamp")
		}
		_, _ = w.Write([]byte(`{"data":{"videos":[],"has_more":false},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	c := NewClient("key", "secret")
	c.BaseURL = server.URL
	c.HTTPClient = server.Client()
	if _, err := c.ListVideos(t.Context(), "token", 0); err != nil {
		t.Fatal(err)
	}
}
