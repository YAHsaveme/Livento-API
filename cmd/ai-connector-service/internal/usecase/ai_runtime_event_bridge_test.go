package usecase

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func TestRuntimeControlEventBridgeBuildsServerSideWebSocketURL(t *testing.T) {
	bridge := NewRuntimeControlEventBridge(context.Background(), nil, RuntimeControlEventBridgeOptions{
		BaseURL:     "https://runtime.example.test/api/v1/",
		ViewerToken: "viewer token/secret",
	})

	got, err := bridge.controlWebSocketURL("runtime/session 1")
	if err != nil {
		t.Fatalf("controlWebSocketURL() error = %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if parsed.Scheme != "wss" || parsed.Host != "runtime.example.test" {
		t.Fatalf("endpoint = %s, want wss://runtime.example.test", got)
	}
	if parsed.Path != "/api/v1/ws/control/runtime%2Fsession%201" {
		t.Fatalf("path = %q, want escaped runtime session path", parsed.Path)
	}
	if parsed.Query().Get("token") != "viewer token/secret" {
		t.Fatal("viewer token was not carried only in the server-side query")
	}
}

func TestNormalizeRuntimeEventType(t *testing.T) {
	tests := []struct {
		input map[string]any
		want  string
	}{
		{input: nil, want: "ai.runtime.event"},
		{input: map[string]any{"type": "control.connected"}, want: "ai.runtime.control.connected"},
		{input: map[string]any{"type": "TTS ready!"}, want: "ai.runtime.tts-ready"},
	}
	for _, test := range tests {
		if got := normalizeRuntimeEventType(test.input); got != test.want {
			t.Fatalf("normalizeRuntimeEventType(%#v) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestIsScriptCompleteEvent(t *testing.T) {
	closing := map[string]any{"type": "coordinator.speak_finished", "action": "close", "state": "completed"}
	if !isScriptCompleteEvent(closing) {
		t.Fatal("the completed closing unit must be recognised")
	}
	for name, event := range map[string]map[string]any{
		"nil":            nil,
		"another unit":   {"type": "coordinator.speak_finished", "action": "sell_product", "state": "completed"},
		"an answer":      {"type": "coordinator.speak_finished", "action": "answer_cluster", "state": "completed"},
		"not completed":  {"type": "coordinator.speak_finished", "action": "close", "state": "cancelled"},
		"another event":  {"type": "director.decision", "action": "close", "state": "completed"},
		"missing fields": {"type": "coordinator.speak_finished"},
	} {
		if isScriptCompleteEvent(event) {
			t.Fatalf("%s must not end the live", name)
		}
	}
}

type scriptEndRecorder struct {
	mu    sync.Mutex
	calls int
	fail  int // fail this many first calls
	done  chan struct{}
}

func (r *scriptEndRecorder) RequestScriptCompleteEnd(_ context.Context, _, _ string) (executioncontract.CommandOutcome, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.calls <= r.fail {
		return executioncontract.CommandOutcome{}, false, errors.New("runtime unavailable")
	}
	select {
	case <-r.done:
	default:
		close(r.done)
	}
	return executioncontract.CommandOutcome{Status: "applied"}, false, nil
}

func newScriptEndBridge(commander ScriptCompleteCommander) *RuntimeControlEventBridge {
	bridge := NewRuntimeControlEventBridge(context.Background(), nil, RuntimeControlEventBridgeOptions{})
	bridge.scriptGrace, bridge.scriptRetry = time.Millisecond, time.Millisecond
	bridge.EndOnScriptComplete(commander)
	return bridge
}

func TestScriptCompleteEndsTheLiveOnceAndRetriesFailures(t *testing.T) {
	recorder := &scriptEndRecorder{fail: 2, done: make(chan struct{})}
	bridge := newScriptEndBridge(recorder)
	session := &domain.AIRuntimeSession{TenantID: "t", StreamSessionID: "s"}
	bridge.scriptCompleted(session)
	bridge.scriptCompleted(session) // a repeated closing event must not send a second End
	select {
	case <-recorder.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the live was not ended after the retries")
	}
	bridge.wg.Wait()
	if recorder.calls != 3 {
		t.Fatalf("calls = %d, want 2 failures then 1 success", recorder.calls)
	}
}

func TestScriptCompleteDoesNothingUnlessEnabled(t *testing.T) {
	bridge := NewRuntimeControlEventBridge(context.Background(), nil, RuntimeControlEventBridgeOptions{})
	bridge.scriptCompleted(&domain.AIRuntimeSession{TenantID: "t", StreamSessionID: "s"})
	bridge.wg.Wait()
	if len(bridge.ended) != 0 {
		t.Fatal("nothing may be scheduled while the feature is off")
	}
}

func TestScriptCompleteRetriesAgainAfterEveryAttemptFailed(t *testing.T) {
	recorder := &scriptEndRecorder{fail: scriptCompleteAttempts, done: make(chan struct{})}
	bridge := newScriptEndBridge(recorder)
	session := &domain.AIRuntimeSession{TenantID: "t", StreamSessionID: "s"}
	bridge.scriptCompleted(session)
	bridge.wg.Wait() // all four attempts failed
	if recorder.calls != scriptCompleteAttempts {
		t.Fatalf("calls = %d, want %d", recorder.calls, scriptCompleteAttempts)
	}
	bridge.scriptCompleted(session) // a later closing event must be allowed to try again
	select {
	case <-recorder.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the end was not retried after the outage")
	}
	bridge.wg.Wait()
}

func TestCloseStopsAPendingEnd(t *testing.T) {
	recorder := &scriptEndRecorder{done: make(chan struct{})}
	bridge := newScriptEndBridge(recorder)
	bridge.scriptGrace = time.Hour
	bridge.scriptCompleted(&domain.AIRuntimeSession{TenantID: "t", StreamSessionID: "s"})
	bridge.Close() // must not wait an hour, nor send the End
	if recorder.calls != 0 {
		t.Fatal("a closed bridge must not end the live")
	}
}
