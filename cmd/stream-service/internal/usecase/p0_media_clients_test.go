package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// httptest servers below are DOUBLES of platform-connector and ai-connector.

func TestMediaPlatformClientUsesBearerAndTenantScopedPathsWithoutSecretsInBodies(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"state": "bound", "destination_id": "d1", "external_session_id": "live-1", "provider_status": "UNPUBLISHED", "stream_health": "good"}})
	}))
	defer server.Close()
	c := NewMediaPlatformClient(server.URL, "s3cret", time.Second)
	ctx := context.Background()
	b, err := c.LiveBinding(ctx, "t 1", "s1")
	if err != nil || b.DestinationID != "d1" || b.State != "bound" {
		t.Fatalf("binding %+v %v", b, err)
	}
	if h, err := c.LiveHealth(ctx, "t 1", "s1"); err != nil || h.StreamHealth != "good" {
		t.Fatalf("health %+v %v", h, err)
	}
	if _, err := c.Publish(ctx, "t 1", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.End(ctx, "t 1", "s1"); err != nil {
		t.Fatal(err)
	}
	want := "GET /internal/v1/facebook-live/sessions/t%201/s1/live-binding"
	if len(seen) != 4 || seen[0] != want || !strings.HasSuffix(seen[2], "/live-publish") || !strings.HasSuffix(seen[3], "/live-end") {
		t.Fatalf("requests = %v", seen)
	}
	if _, err := NewMediaPlatformClient(server.URL, "wrong", time.Second).LiveBinding(ctx, "t", "s"); err == nil {
		t.Fatal("wrong secret accepted")
	}
	if NewMediaPlatformClient(server.URL, "", time.Second) != nil {
		t.Fatal("client built without a secret")
	}
}

func TestMediaRuntimeClientMapsExecutionAndEvidenceRejections(t *testing.T) {
	var posted map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Livento-Internal-Secret") != "int" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"state": map[string]any{"tenant_id": "t", "business_session_id": "s", "runtime_session_id": "rt", "generation": "g",
					"runtime_ready": true, "opening_turn_id": "turn-1", "media_readiness": map[string]any{"readiness_id": "mr:1"}},
				"opening_media": map[string]any{"opening_turn_id": "turn-1", "media_utterance_id": "u1", "playback_started_at": "2026-09-30T10:00:00Z"}}})
		default:
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &posted)
			if posted["kind"] == "first_ai_broadcast" {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"success":false,"error":{"code":"uncorrelated_media","message":"x"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"status":"applied"}}`))
		}
	}))
	defer server.Close()
	c := NewMediaRuntimeClient(server.URL, "int", time.Second)
	ctx := context.Background()
	view, err := c.GetExecution(ctx, "t", "s")
	if err != nil || view.Identity.Generation != "g" || view.ReadinessID != "mr:1" || view.Opening == nil || view.Opening.PlaybackStartedAt == nil {
		t.Fatalf("view %+v %v", view, err)
	}
	if err := c.SubmitRuntimeReady(ctx, "t", "s", domain.RuntimeReadyEvidence{ExpectedGeneration: "g", ReadinessID: "mr:1", EgressID: "EG"}); err != nil {
		t.Fatal(err)
	}
	if posted["kind"] != "runtime_ready" || posted["expected_generation"] != "g" || posted["egress_id"] != "EG" {
		t.Fatalf("posted = %v", posted)
	}
	err = c.SubmitFirstBroadcast(ctx, "t", "s", domain.FirstBroadcastEvidence{ExpectedGeneration: "g", MediaEvidenceID: "me:1"})
	var rejected *domain.MediaEvidenceError
	if !errors.As(err, &rejected) || rejected.Code != "uncorrelated_media" || !errors.Is(err, domain.ErrMediaEvidenceRejected) {
		t.Fatalf("err = %v", err)
	}
	for _, key := range []string{"stream_url", "secure_stream_url", "stream_key"} {
		if _, has := posted[key]; has {
			t.Fatalf("evidence body carries %s", key)
		}
	}
}

func TestBroadcastDestinationResolverAcceptsStandardEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"destinations":[{"url":"rtmps://a/b"}]}}`))
	}))
	defer server.Close()
	urls, err := NewBroadcastDestinationClient(server.URL, "s", time.Second).ResolveBroadcastDestinationURLs(context.Background(), "t", []string{"d1"})
	if err != nil || len(urls) != 1 {
		t.Fatalf("urls=%v err=%v", urls, err)
	}
}
