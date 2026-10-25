package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

// liveFollowFixture mirrors the Runtime contract (live-follow-events.md, schema_version 1) including a field this API
// does not know: it must reach Studio untouched.
const liveFollowFixture = `{"schema_version":1,"enabled":true,"tenant_id":"tenant-1","business_session_id":"stream-1",
"runtime_session_id":"rt-1","generation":"gen-1","stream_epoch":"ep-1","watermark":17,"dropped_events":2,
"membership_revision":1,"observed_at":"2026-10-25T00:00:00Z","future_field":{"x":[1,2]},
"position":{"phase":"answering_comment","topic_code":"shipping","script_cursor":{"next_unit_index":3}},
"comments":[{"comment_id":"c1","comment_key":"facebook/acc-1/live-1/msg-c1","state":"answered","turn_id":"t1","updated_sequence":10}],
"turns":[{"turn_id":"t1","status":"completed","member_count":2,"member_ids":["c1","c2"],"response_kind":"answer"}],
"limits":{"comments":200,"turns":10,"member_ids_per_turn":200}}`

func TestLiveFollowHTTPResponseBodyLimit(t *testing.T) {
	const limit = 1 << 20
	// Keep the entire JSON object inside the limit. Silent truncation would
	// accept every oversized case after discarding the trailing bytes.
	atLimit := liveFollowFixture + strings.Repeat(" ", limit-len(liveFollowFixture))
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"exactly 1 MiB", atLimit, false},
		{"1 MiB plus 1 byte", atLimit + "x", true},
		{"JSON plus excess whitespace", atLimit + strings.Repeat(" ", 4096), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)
			got, err := client.GetLiveFollow(context.Background(), "rt-1")
			if tc.wantErr {
				if !errors.Is(err, domain.ErrAIRuntimeUnavailable) || got != nil {
					t.Fatalf("snapshot bytes = %d, err = %v; want unavailable and no snapshot", len(got), err)
				}
				return
			}
			if err != nil || !json.Valid(got) || !strings.Contains(string(got), `"future_field"`) {
				t.Fatalf("snapshot bytes = %d, err = %v; want valid snapshot", len(got), err)
			}
		})
	}
}

type liveFollowProvider struct {
	*trackingRuntimeProvider
	body json.RawMessage
	err  error
	got  string
}

func (p *liveFollowProvider) GetLiveFollow(ctx context.Context, runtimeSessionID string) (json.RawMessage, error) {
	p.got = runtimeSessionID
	if p.err == nil {
		if _, ok := ctx.Deadline(); !ok {
			return nil, errors.New("no deadline on the Runtime read")
		}
	}
	return p.body, p.err
}

func newLiveFollowProvider(body string, err error) *liveFollowProvider {
	return &liveFollowProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}, body: json.RawMessage(body), err: err}
}

func liveFollowControl(provider *liveFollowProvider, metadata map[string]any) *aiRuntimeControlUsecase {
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		TenantID: "tenant-1", StreamSessionID: "stream-1", RuntimeSessionID: "rt-1",
		Status: domain.AIRuntimeSessionStatusActive, Metadata: metadata,
	}}
	return NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{}).(*aiRuntimeControlUsecase)
}

func p0Metadata() map[string]any {
	return map[string]any{"execution_contract": executioncontract.Version, "execution_generation": "gen-1"}
}

func TestLiveFollowSnapshotIsPassedThroughUnchanged(t *testing.T) {
	provider := newLiveFollowProvider(liveFollowFixture, nil)
	got, err := liveFollowControl(provider, p0Metadata()).GetLiveFollow(context.Background(), "tenant-1", "stream-1")
	if err != nil {
		t.Fatal(err)
	}
	if provider.got != "rt-1" {
		t.Fatalf("asked the Runtime for %q", provider.got)
	}
	var want, have map[string]any
	if json.Unmarshal([]byte(liveFollowFixture), &want) != nil || json.Unmarshal(got, &have) != nil || !reflect.DeepEqual(want, have) {
		t.Fatalf("snapshot changed:\n%s", got)
	}
}

func TestLiveFollowSnapshotRefusesAnotherSession(t *testing.T) {
	for name, field := range map[string]string{
		"tenant": `"tenant_id":"tenant-1"`, "business session": `"business_session_id":"stream-1"`,
		"runtime session": `"runtime_session_id":"rt-1"`, "generation": `"generation":"gen-1"`,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(liveFollowFixture, field) {
				t.Fatalf("fixture lacks %s", field)
			}
			other := strings.Replace(liveFollowFixture, field, strings.Replace(field, "-1", "-other", 1), 1)
			_, err := liveFollowControl(newLiveFollowProvider(other, nil), p0Metadata()).GetLiveFollow(context.Background(), "tenant-1", "stream-1")
			if !errors.Is(err, ErrLiveFollowSessionMismatch) {
				t.Fatalf("err = %v, want mismatch", err)
			}
		})
	}
}

func TestLiveFollowDisabledCases(t *testing.T) {
	for name, tc := range map[string]struct {
		provider *liveFollowProvider
		metadata map[string]any
		reason   string
	}{
		"runtime flag off":       {newLiveFollowProvider(`{"schema_version":1,"enabled":false}`, nil), p0Metadata(), "runtime_disabled"},
		"runtime 404 (detached)": {newLiveFollowProvider("", &AIRuntimeHTTPError{StatusCode: 404, Detail: "unknown_session"}), p0Metadata(), "not_attached"},
		"session without P0":     {newLiveFollowProvider(liveFollowFixture, nil), map[string]any{}, "no_execution_contract"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := liveFollowControl(tc.provider, tc.metadata).GetLiveFollow(context.Background(), "tenant-1", "stream-1")
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			_ = json.Unmarshal(got, &out)
			if out["enabled"] != false || out["reason"] != tc.reason || out["schema_version"] != float64(1) || len(out) != 3 {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestLiveFollowUnknownStreamIsDisabledNotAnError(t *testing.T) {
	repo := &memoryRuntimeControlRepo{}
	control := NewAIRuntimeControlUsecase(repo, repo, newLiveFollowProvider(liveFollowFixture, nil), AIRuntimeControlOptions{}).(*aiRuntimeControlUsecase)
	got, err := control.GetLiveFollow(context.Background(), "tenant-2", "stream-x")
	if err != nil || !strings.Contains(string(got), `"enabled":false`) {
		t.Fatalf("got %s err %v", got, err)
	}
}

func TestLiveFollowRuntimeFailuresAreErrors(t *testing.T) {
	for name, provider := range map[string]*liveFollowProvider{
		"timeout":     newLiveFollowProvider("", context.DeadlineExceeded),
		"runtime 500": newLiveFollowProvider("", &AIRuntimeHTTPError{StatusCode: 500, Detail: "boom internal"}),
		"not json":    newLiveFollowProvider(`<html>`, nil),
		"no version":  newLiveFollowProvider(`{"enabled":true}`, nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := liveFollowControl(provider, p0Metadata()).GetLiveFollow(context.Background(), "tenant-1", "stream-1")
			if err == nil || got != nil || errors.Is(err, ErrLiveFollowSessionMismatch) {
				t.Fatalf("got %s err %v", got, err)
			}
		})
	}
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []eventbus.Event
	topics []string
}

func (r *recordingPublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.topics = append(r.topics, topic)
	r.events = append(r.events, event)
	return nil
}

func liveFollowEvent(overrides map[string]any) map[string]any {
	event := map[string]any{
		"type": "live_follow.turn.completed", "schema_version": float64(1), "source_event_id": "turn:t1:completed:1",
		"tenant_id": "tenant-1", "business_session_id": "stream-1", "runtime_session_id": "rt-1", "generation": "gen-1",
		"stream_epoch": "ep-1", "follow_sequence": float64(18), "turn_id": "t1", "reason_code": "completed",
		"response_kind": "answer", "future_field": "kept",
	}
	for key, value := range overrides {
		event[key] = value
	}
	return event
}

func TestLiveFollowEventScopeGuard(t *testing.T) {
	session := &domain.AIRuntimeSession{TenantID: "tenant-1", StreamSessionID: "stream-1", RuntimeSessionID: "rt-1", Metadata: map[string]any{"execution_generation": "gen-1"}}
	for name, tc := range map[string]struct {
		event map[string]any
		want  bool
	}{
		"matching":                  {liveFollowEvent(nil), true},
		"null envelope (non-P0)":    {liveFollowEvent(map[string]any{"tenant_id": nil, "business_session_id": nil, "generation": nil}), true},
		"other tenant":              {liveFollowEvent(map[string]any{"tenant_id": "tenant-2"}), false},
		"other business session":    {liveFollowEvent(map[string]any{"business_session_id": "stream-2"}), false},
		"other runtime session":     {liveFollowEvent(map[string]any{"runtime_session_id": "rt-2"}), false},
		"old generation":            {liveFollowEvent(map[string]any{"generation": "gen-0"}), false},
		"non-string tenant":         {liveFollowEvent(map[string]any{"tenant_id": 7}), false},
		"other event type, any ids": {map[string]any{"type": "coordinator.speak_finished", "tenant_id": "tenant-2"}, true},
	} {
		if got := liveFollowEventInScope(session, tc.event); got != tc.want {
			t.Errorf("%s: in scope = %v, want %v", name, got, tc.want)
		}
	}
}

func TestBridgeDropsForeignLiveFollowEventsAndKeepsEpochAndOrder(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for _, event := range []map[string]any{
			liveFollowEvent(map[string]any{"follow_sequence": 1, "source_event_id": "a"}),
			liveFollowEvent(map[string]any{"follow_sequence": 2, "source_event_id": "foreign", "tenant_id": "tenant-2"}),
			liveFollowEvent(map[string]any{"follow_sequence": 9, "source_event_id": "c", "stream_epoch": "ep-2"}),
		} {
			_ = conn.WriteJSON(event)
		}
		time.Sleep(500 * time.Millisecond)
	}))
	defer server.Close()
	publisher := &recordingPublisher{}
	bridge := NewRuntimeControlEventBridge(context.Background(), publisher, RuntimeControlEventBridgeOptions{BaseURL: server.URL, PublishTimeout: time.Second})
	defer bridge.Close()
	bridge.Start(&domain.AIRuntimeSession{TenantID: "tenant-1", StreamSessionID: "stream-1", RuntimeSessionID: "rt-1", Metadata: map[string]any{"execution_generation": "gen-1"}})
	time.Sleep(300 * time.Millisecond)
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	var ids []string
	for _, event := range publisher.events {
		inner := event.Payload.(map[string]any)["event"].(map[string]any)
		ids = append(ids, inner["source_event_id"].(string)+"/"+inner["stream_epoch"].(string))
	}
	if strings.Join(ids, ",") != "a/ep-1,c/ep-2" {
		t.Fatalf("relayed %v, want the foreign tenant event dropped and epoch kept", ids)
	}
}

func TestLiveFollowEventIsRelayedWithEveryField(t *testing.T) {
	publisher := &recordingPublisher{}
	bridge := NewRuntimeControlEventBridge(context.Background(), publisher, RuntimeControlEventBridgeOptions{PublishTimeout: time.Second})
	session := &domain.AIRuntimeSession{TenantID: "tenant-1", StreamSessionID: "stream-1", RuntimeSessionID: "rt-1"}
	event := liveFollowEvent(nil)
	if err := bridge.publish(context.Background(), session, event); err != nil {
		t.Fatal(err)
	}
	published := publisher.events[0]
	if publisher.topics[0] != TopicAIRuntimeControlEvent || published.EventType != "ai.runtime.live_follow.turn.completed" ||
		published.TenantID != "tenant-1" || published.SessionID != "stream-1" {
		t.Fatalf("topic/type/scope: %s %s %s/%s", publisher.topics[0], published.EventType, published.TenantID, published.SessionID)
	}
	payload, _ := published.Payload.(map[string]any)
	if !reflect.DeepEqual(payload["event"], event) {
		t.Fatalf("event changed: %#v", payload["event"])
	}
}
