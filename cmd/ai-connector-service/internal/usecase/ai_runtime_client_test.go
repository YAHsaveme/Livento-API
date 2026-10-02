package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestHTTPAIRuntimeClientSubmitLiveInput(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotIdempotencyKey string
	var gotReq domain.AIRuntimeEventsRequest

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotIdempotencyKey = r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(domain.AIRuntimeEventsResponse{
			Accepted: 1,
			Events: []domain.AIRuntimeEventOutcome{{
				EventID: "idem-1", Status: "accepted", CommentID: "comment-1",
			}},
		})
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClient(server.URL, "secret-token", time.Second, nil)
	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", domain.LiveChatInputRequest{
		ContractVersion: "p0.v1", BusinessSessionID: "stream-1",
		ConnectedAccountID: "page-1", ExternalSessionID: "live-1",
		SourceMessageID: "message-1", ModerationRef: "queue-1",
		RequestID:      "req-chat-1",
		IdempotencyKey: "idem-1",
		TenantID:       "tenant-1",
		StreamID:       "stream-1",
		Input: domain.LiveChatInput{
			Type:     domain.LiveChatInputType,
			Platform: "tiktok",
			Message:  "Hello",
			UserID:   "viewer-1", ReceivedAt: time.Date(2026, 9, 24, 2, 0, 0, 0, time.UTC),
		},
		OutputRequested: domain.LiveChatOutputRequested{Text: true},
	})
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	if resp.AIJobID != "comment-1" {
		t.Fatalf("ai job id = %s, want comment-1", resp.AIJobID)
	}
	if gotPath != "/api/v1/sessions/ai-sess-1/events" {
		t.Fatalf("path = %s, want /api/v1/sessions/ai-sess-1/events", gotPath)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("auth = %q, want bearer token", gotAuth)
	}
	if gotIdempotencyKey != "idem-1" {
		t.Fatalf("idempotency key = %q, want idem-1", gotIdempotencyKey)
	}
	if len(gotReq.Events) != 1 || gotReq.Events[0].Payload.Text != "Hello" || gotReq.Events[0].Type != "viewer.comment" {
		t.Fatalf("request = %#v", gotReq)
	}
	// P0-FB-013 F1: the per-event delivery outcomes only exist upstream when the
	// caller opts in. Without this the deployed API can never observe not_ready,
	// routed, consumed or queue_full, and the handler above would silently miss it.
	if !gotReq.DeliveryOutcomesV1 {
		t.Fatal("live-chat request did not carry delivery_outcomes_v1=true")
	}
	got := gotReq.Events[0]
	if got.ContractVersion != "p0.v1" || got.TenantID != "tenant-1" || got.BusinessSessionID != "stream-1" || got.ConnectedAccountID != "page-1" || got.ExternalSessionID != "live-1" || got.SourceMessageID != "message-1" || got.ModerationRef != "queue-1" || got.Viewer.ViewerID != "viewer-1" || got.OccurredAt != float64(time.Date(2026, 9, 24, 2, 0, 0, 0, time.UTC).Unix()) {
		t.Fatalf("serialized P0 event provenance = %#v", got)
	}
}

func TestHTTPAIRuntimeClientSubmitGenerationRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/generation/jobs" {
			t.Fatalf("path = %s, want /v1/generation/jobs", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request_id":"req-1","status":"accepted","ai_job_id":"ai-job-1"}`))
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)
	aiJobID, err := client.SubmitGenerationRequest(context.Background(), AIRuntimeRequest{
		RequestID:      "req-1",
		IdempotencyKey: "idem-1",
		TenantID:       "tenant-1",
	})
	if err != nil {
		t.Fatalf("SubmitGenerationRequest() error = %v", err)
	}
	if aiJobID != "ai-job-1" {
		t.Fatalf("ai job id = %s, want ai-job-1", aiJobID)
	}
}

func TestHTTPAIRuntimeClientReturnsStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "runtime down", http.StatusBadGateway)
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)
	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", domain.LiveChatInputRequest{
		RequestID:      "req-chat-1",
		IdempotencyKey: "idem-1",
		TenantID:       "tenant-1",
		StreamID:       "stream-1",
		Input:          domain.LiveChatInput{Type: domain.LiveChatInputType, Message: "Hello"},
	})
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want status error")
	}
}

func TestHTTPAIRuntimeClientUsesCurrentSessionContractAndAuthPlanes(t *testing.T) {
	type requestRecord struct {
		path string
		auth string
	}
	var requests []requestRecord
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, requestRecord{
			path: r.URL.Path,
			auth: r.Header.Get("Authorization"),
		})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/sessions":
			_, _ = w.Write([]byte(`{"session_id":"runtime-1","livekit_url":"ws://livekit","livekit_client_token":"short-lived","mode":"SANDBOX"}`))
		case "/api/v1/engines":
			_, _ = w.Write([]byte(`{"llm":"ready"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL:   server.URL + "/api/v1/",
		ViewerKey: "viewer-secret",
		AdminKey:  "admin-secret",
		Timeout:   time.Second,
	})
	started, err := client.StartRuntimeSession(context.Background(), "", true)
	if err != nil {
		t.Fatalf("StartRuntimeSession() error = %v", err)
	}
	if started.SessionID != "runtime-1" || started.LiveKitClientToken != "short-lived" {
		t.Fatalf("start response = %#v", started)
	}
	if _, err := client.EngineStatus(context.Background()); err != nil {
		t.Fatalf("EngineStatus() error = %v", err)
	}

	if len(requests) != 2 {
		t.Fatalf("request count = %d, want 2", len(requests))
	}
	if requests[0] != (requestRecord{path: "/api/v1/sessions", auth: "Bearer viewer-secret"}) {
		t.Fatalf("viewer request = %#v", requests[0])
	}
	if requests[1] != (requestRecord{path: "/api/v1/engines", auth: "Bearer admin-secret"}) {
		t.Fatalf("admin request = %#v", requests[1])
	}
}

func TestHTTPAIRuntimeClientApprovesMerchantSetOverAdminBoundary(t *testing.T) {
	var actor string
	var authorization string
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/script-sets/script-set-1/approve-batch" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		actor = r.Header.Get("X-Livento-Approval-Actor")
		authorization = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode approval request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"approvals":{}}`))
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL:   server.URL,
		ViewerKey: "viewer-secret",
		AdminKey:  "admin-secret",
		Timeout:   time.Second,
	})
	if _, err := client.ApproveMerchantScriptSet(context.Background(), "script-set-1", "owner-1", map[string]any{
		"product_ids": []string{"P001"},
		"version_ids": map[string]string{"P001": "version-1"},
	}); err != nil {
		t.Fatalf("ApproveMerchantScriptSet() error = %v", err)
	}
	if authorization != "Bearer admin-secret" || actor != "owner-1" {
		t.Fatalf("approval boundary headers = auth %q actor %q", authorization, actor)
	}
	if _, exists := payload["actor"]; exists {
		t.Fatalf("actor leaked into forgeable approval body: %#v", payload)
	}
	if _, exists := payload["actor_authorized"]; exists {
		t.Fatalf("authorization flag leaked into approval body: %#v", payload)
	}
}

func TestHTTPAIRuntimeClientCanReadApprovedTextVerbatim(t *testing.T) {
	var payload domain.AIRuntimeSayRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions/runtime-1/say" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode say request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClient(server.URL+"/api/v1", "viewer-secret", time.Second, nil)
	if _, err := client.Say(context.Background(), "runtime-1", domain.AIRuntimeSayRequest{
		Text:     "Nội dung đã được duyệt",
		Generate: false,
	}); err != nil {
		t.Fatalf("Say() error = %v", err)
	}
	if payload.Text != "Nội dung đã được duyệt" || payload.Generate {
		t.Fatalf("payload = %#v, want generate=false", payload)
	}
}

func TestHTTPAIRuntimeClientUsesOperationalHealthRoutesWithoutAuth(t *testing.T) {
	type requestRecord struct {
		method string
		path   string
		auth   string
	}
	var requests []requestRecord
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, requestRecord{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
		})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health/live":
			_, _ = w.Write([]byte(`{"ok":true,"status":"live","render_backend":"gpu"}`))
		case "/health/ready":
			_, _ = w.Write([]byte(`{"ok":true,"status":"ready","render_backend":"gpu"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL:   server.URL + "/api/v1/",
		ViewerKey: "viewer-secret",
		AdminKey:  "admin-secret",
		Timeout:   time.Second,
	})
	if health, err := client.Health(context.Background()); err != nil {
		t.Fatalf("Health() error = %v", err)
	} else if !health.OK || health.Status != "live" {
		t.Fatalf("Health() = %#v", health)
	}
	if readiness, err := client.Readiness(context.Background()); err != nil {
		t.Fatalf("Readiness() error = %v", err)
	} else if !readiness.OK || readiness.Status != "ready" {
		t.Fatalf("Readiness() = %#v", readiness)
	}

	want := []requestRecord{
		{method: http.MethodGet, path: "/health/live"},
		{method: http.MethodGet, path: "/health/ready"},
	}
	if len(requests) != len(want) {
		t.Fatalf("request count = %d, want %d", len(requests), len(want))
	}
	for index := range want {
		if requests[index] != want[index] {
			t.Fatalf("request %d = %#v, want %#v", index, requests[index], want[index])
		}
	}
}

// Codex r3 F2: internal lifecycle Stop carries the admin token in the internal
// cleanup header (viewer auth stays the bearer), so a marked P0 session's
// Runtime /stop accepts it while viewer-only callers cannot.
func TestHTTPAIRuntimeClientStopSendsInternalCleanupHeader(t *testing.T) {
	var auth, cleanup string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, cleanup = r.Header.Get("Authorization"), r.Header.Get(RuntimeInternalCleanupHeader)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL: server.URL + "/api/v1/", ViewerKey: "viewer-secret", AdminKey: "admin-secret", Timeout: time.Second,
	})
	if err := client.Stop(context.Background(), "runtime-1"); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer viewer-secret" || cleanup != "admin-secret" {
		t.Fatalf("auth=%q cleanup=%q", auth, cleanup)
	}
}
