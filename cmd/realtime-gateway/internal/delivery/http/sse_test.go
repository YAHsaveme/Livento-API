package httpdelivery

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
)

func TestPublishEventRequiresInternalSecret(t *testing.T) {
	hub := broker.NewHub(broker.Options{})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{InternalSecret: "secret"})
	body, _ := json.Marshal(testHTTPEvent("evt-1"))

	req := httptest.NewRequest(http.MethodPost, "/internal/realtime/events", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	handler.PublishEvent(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestPublishEventAcceptsValidInternalSecret(t *testing.T) {
	hub := broker.NewHub(broker.Options{})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{InternalSecret: "secret"})
	body, _ := json.Marshal(testHTTPEvent("evt-1"))

	req := httptest.NewRequest(http.MethodPost, "/internal/realtime/events", bytes.NewReader(body))
	req.Header.Set("X-Livento-Internal-Secret", "secret")
	rec := httptest.NewRecorder()

	handler.PublishEvent(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d body=%s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
}

func TestHandleStatsIncludesSubscriberStats(t *testing.T) {
	hub := broker.NewHub(broker.Options{})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{
		InternalSecret: "secret",
		SubscriberStats: func() any {
			return map[string]any{"received": 3, "relayed": 2}
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/internal/realtime/stats", nil)
	req.Header.Set("X-Realtime-Internal-Secret", "secret")
	rec := httptest.NewRecorder()

	handler.HandleStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("stats response missing data wrapper: %#v", body)
	}
	if _, ok := data["hub"]; !ok {
		t.Fatalf("stats response missing hub: %#v", body)
	}
	if _, ok := data["event_subscriber"]; !ok {
		t.Fatalf("stats response missing event_subscriber: %#v", body)
	}
}

func TestStreamSessionEventsWritesSSEPayload(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{HeartbeatInterval: time.Hour})

	r := chi.NewRouter()
	handler.RegisterPublicRoutes(r)

	server := httptest.NewServer(r)
	defer server.Close()

	resp, err := server.Client().Get(server.URL + "/workspaces/tenant-1/streams/sess-1/events")
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(resp.Body)
	connected := readUntilSSEContains(t, reader, "connected")
	if !strings.Contains(connected, "retry: 5000") {
		t.Fatalf("SSE connected block missing retry directive: %s", connected)
	}
	if _, err := hub.Publish(testHTTPEvent("evt-1")); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	body := readUntilSSEContains(t, reader, "event: ai.response.received")

	if !strings.Contains(body, "id: evt-1") {
		t.Fatalf("SSE body missing id: %s", body)
	}
	if !strings.Contains(body, `"tenant_id":"tenant-1"`) {
		t.Fatalf("SSE body missing tenant payload: %s", body)
	}
}

func TestStreamSessionEventsReplaysLastEventID(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{HeartbeatInterval: time.Hour})

	if _, err := hub.Publish(testHTTPEvent("evt-1")); err != nil {
		t.Fatalf("Publish(evt-1) error = %v", err)
	}
	if _, err := hub.Publish(testHTTPEvent("evt-2")); err != nil {
		t.Fatalf("Publish(evt-2) error = %v", err)
	}

	r := chi.NewRouter()
	handler.RegisterPublicRoutes(r)

	server := httptest.NewServer(r)
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/workspaces/tenant-1/streams/sess-1/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Last-Event-ID", "evt-1")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("X-Livento-Last-Event-ID"); got != "evt-1" {
		t.Fatalf("X-Livento-Last-Event-ID = %q, want evt-1", got)
	}
	if got := resp.Header.Get("X-Livento-Replay-Count"); got != "1" {
		t.Fatalf("X-Livento-Replay-Count = %q, want 1", got)
	}

	reader := bufio.NewReader(resp.Body)
	body := readUntilSSEContains(t, reader, "id: evt-2")
	if strings.Contains(body, "id: evt-1") {
		t.Fatalf("replay included already acknowledged event: %s", body)
	}
}

func TestStreamSessionEventsReportsReplayGapForExpiredLastEventID(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 2})
	handler := NewSSEHandler(hub, nil, SSEHandlerOptions{
		HeartbeatInterval: time.Hour,
		ReconnectRetry:    2 * time.Second,
	})

	for _, eventID := range []string{"evt-1", "evt-2", "evt-3"} {
		if _, err := hub.Publish(testHTTPEvent(eventID)); err != nil {
			t.Fatalf("Publish(%s) error = %v", eventID, err)
		}
	}

	r := chi.NewRouter()
	handler.RegisterPublicRoutes(r)

	server := httptest.NewServer(r)
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/workspaces/tenant-1/streams/sess-1/events?lastEventId=evt-1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("X-Livento-Replay-Gap"); got != "true" {
		t.Fatalf("X-Livento-Replay-Gap = %q, want true", got)
	}

	reader := bufio.NewReader(resp.Body)
	connected := readUntilSSEContains(t, reader, "connected")
	if !strings.Contains(connected, "retry: 2000") {
		t.Fatalf("SSE connected block missing configured retry: %s", connected)
	}
	gap := readUntilSSEContains(t, reader, `"oldest_event_id":"evt-2"`)
	if !strings.Contains(gap, "event: replay.gap") {
		t.Fatalf("gap response missing event type: %s", gap)
	}
	if !strings.Contains(gap, `"last_event_id":"evt-1"`) {
		t.Fatalf("gap payload missing last event id: %s", gap)
	}
	if !strings.Contains(gap, `"oldest_event_id":"evt-2"`) {
		t.Fatalf("gap payload missing oldest event id: %s", gap)
	}
	replay := readUntilSSEContains(t, reader, "id: evt-2")
	if !strings.Contains(replay, "id: evt-2") {
		t.Fatalf("replay missing first available event: %s", replay)
	}
}

type sseLineRead struct {
	line string
	err  error
}

func readUntilSSEContains(t *testing.T, reader *bufio.Reader, needle string) string {
	t.Helper()
	deadline := time.After(time.Second)
	var body strings.Builder
	for {
		lineRead := make(chan sseLineRead, 1)
		go func() {
			line, err := reader.ReadString('\n')
			lineRead <- sseLineRead{line: line, err: err}
		}()

		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %q in body: %s", needle, body.String())
		case result := <-lineRead:
			if result.err != nil {
				t.Fatalf("read SSE stream: %v; body=%s", result.err, body.String())
			}
			body.WriteString(result.line)
			if strings.Contains(body.String(), needle) {
				return body.String()
			}
		}
	}
}

func testHTTPEvent(eventID string) domain.Event {
	return domain.Event{
		EventID:      eventID,
		EventType:    domain.TopicAIResponseReceived,
		EventVersion: domain.DefaultEventVersion,
		TenantID:     "tenant-1",
		SessionID:    "sess-1",
		OccurredAt:   time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"text": "Xin chao",
		},
	}
}
