package facebookapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// realishGraph mimics observed real Graph v26.0 behavior: create returns no
// status; the page list edge omits unpublished videos; GET by id returns status.
// ownerBlock controls whether the node exposes video{from{id}}.
func realishGraph(t *testing.T, videoOwner string, ownerBlock bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer page-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v26.0/page-a/live_videos":
			_, _ = w.Write([]byte(`{"id":"live-a","stream_url":"rtmp://x","secure_stream_url":"rtmps://destination.invalid/opaque","stream_secondary_urls":[],"secure_stream_secondary_urls":[]}`))
		case "GET /v26.0/page-a/live_videos":
			_, _ = w.Write([]byte(`{"data":[{"id":"old-vod"}]}`))
		case "GET /v26.0/live-a":
			if ownerBlock && strings.Contains(r.URL.Query().Get("fields"), "video{from{id}}") {
				_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://destination.invalid/opaque","video":{"from":{"id":"` + videoOwner + `"},"id":"v1"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"live-a","status":"UNPUBLISHED","secure_stream_url":"rtmps://destination.invalid/opaque"}`))
		case "GET /v26.0/gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found","code":803}}`))
		case "GET /v26.0/flaky":
			w.WriteHeader(http.StatusBadGateway)
		case "GET /v26.0/missing":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported get request","code":100}}`))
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
}

func liveTestClient(t *testing.T, server *httptest.Server) *Client {
	client, err := NewClient(Config{BaseURL: server.URL + "/v26.0", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestLiveVideoLifecycleMatchesRealGraphShapes(t *testing.T) {
	server := realishGraph(t, "page-a", true)
	defer server.Close()
	client := liveTestClient(t, server)
	ctx := context.Background()
	created, err := client.CreateUnpublishedLiveVideo(ctx, "page-token", "page-a", "title", "description")
	if err != nil || created.ID != "live-a" || created.Status != "" {
		t.Fatalf("create = %#v, %v", created, err)
	}
	resolved, err := client.GetLiveVideo(ctx, "page-token", created.ID)
	if err != nil || resolved.Status != "UNPUBLISHED" || resolved.SecureStreamURL == "" {
		t.Fatalf("resolve = %#v, %v", resolved, err)
	}
	// Unpublished video is absent from the list edge but owned via video.from.
	verified, err := client.GetPageLiveVideo(ctx, "page-token", "page-a", "live-a")
	if err != nil || verified.Status != "UNPUBLISHED" || strings.Contains(marshalLiveVideo(t, verified), "destination.invalid") {
		t.Fatalf("verify = %#v, %v", verified, err)
	}
	if err := client.PublishLiveVideo(ctx, "page-token", "live-a"); err != nil {
		t.Fatal(err)
	}
	if err := client.EndLiveVideo(ctx, "page-token", "live-a"); err != nil {
		t.Fatal(err)
	}
}

func TestGetPageLiveVideoRejectsLiveOwnedByAnotherPage(t *testing.T) {
	server := realishGraph(t, "page-b", true)
	defer server.Close()
	if _, err := liveTestClient(t, server).GetPageLiveVideo(context.Background(), "page-token", "page-a", "live-a"); err != ErrLiveVideoNotFound {
		t.Fatalf("error = %v", err)
	}
}

func TestGetPageLiveVideoFailsClosedWithoutOwnerProof(t *testing.T) {
	// Owner not exposed and video absent from the list edge: cannot prove.
	server := realishGraph(t, "", false)
	defer server.Close()
	if _, err := liveTestClient(t, server).GetPageLiveVideo(context.Background(), "page-token", "page-a", "live-a"); err != ErrLiveVideoNotFound {
		t.Fatalf("error = %v", err)
	}
}

func TestGetPageLiveVideoUnknownIDIsNotAccepted(t *testing.T) {
	server := realishGraph(t, "page-a", true)
	defer server.Close()
	if _, err := liveTestClient(t, server).GetPageLiveVideo(context.Background(), "page-token", "page-a", "missing"); err == nil {
		t.Fatal("unknown id must not verify")
	}
}

func TestGetPageLiveVideoNodeGetHTTPErrorsAreProviderErrorsNotNotFound(t *testing.T) {
	server := realishGraph(t, "page-a", true)
	defer server.Close()
	for id, want := range map[string]int{"gone": http.StatusNotFound, "flaky": http.StatusBadGateway} {
		_, err := liveTestClient(t, server).GetPageLiveVideo(context.Background(), "page-token", "page-a", id)
		var apiErr *APIError
		if err == ErrLiveVideoNotFound || !errors.As(err, &apiErr) || apiErr.StatusCode != want {
			t.Fatalf("%s: error = %#v, want APIError %d", id, err, want)
		}
	}
}

func marshalLiveVideo(t *testing.T, live *LiveVideo) string {
	encoded, err := json.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
