package facebookapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveVideoLifecycleUsesVerifiedPageEdgesAndNeverSerializesDestination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer page-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v26.0/page-a/live_videos":
			if r.URL.Query().Get("status") != "UNPUBLISHED" {
				t.Errorf("create status = %q", r.URL.Query().Get("status"))
			}
			_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://destination.invalid/opaque"}`))
		case "GET /v26.0/page-a/live_videos":
			_, _ = w.Write([]byte(`{"data":[{"id":"live-a"}]}`))
		case "GET /v26.0/live-a":
			if r.URL.Query().Get("fields") != "id,status,secure_stream_url" {
				t.Errorf("lookup fields = %q", r.URL.Query().Get("fields"))
			}
			_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://destination.invalid/opaque"}`))
		case "POST /v26.0/live-a":
			if r.URL.Query().Get("status") == "LIVE_NOW" || r.URL.Query().Get("end_live_video") == "true" {
				_, _ = w.Write([]byte(`{"success":true}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.CreateUnpublishedLiveVideo(context.Background(), "page-token", "page-a", "title", "description")
	if err != nil || created.ID != "live-a" || created.SecureStreamURL == "" {
		t.Fatalf("create = %#v, %v", created, err)
	}
	verified, err := client.GetPageLiveVideo(context.Background(), "page-token", "page-a", "live-a")
	if err != nil || verified.ID != "live-a" || strings.Contains(marshalLiveVideo(t, verified), "destination.invalid") {
		t.Fatalf("verify = %#v, %v", verified, err)
	}
	if err := client.PublishLiveVideo(context.Background(), "page-token", "live-a"); err != nil {
		t.Fatal(err)
	}
	if err := client.EndLiveVideo(context.Background(), "page-token", "live-a"); err != nil {
		t.Fatal(err)
	}
}

func TestGetPageLiveVideoRejectsIDNotOwnedByExpectedPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"data":[{"id":"other-live"}]}`)) }))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetPageLiveVideo(context.Background(), "page-token", "page-a", "live-a")
	if err != ErrLiveVideoNotFound {
		t.Fatalf("error = %v", err)
	}
}

func marshalLiveVideo(t *testing.T, live *LiveVideo) string {
	encoded, err := json.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
