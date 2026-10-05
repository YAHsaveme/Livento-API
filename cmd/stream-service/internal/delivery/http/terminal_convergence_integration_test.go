package httpdelivery_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 step 3: the real router, usecase and repository against PostgreSQL. The business row
// converges onto a durable terminal record only for the current generation and runtime session, and a
// terminal row is never rewritten.

func (e *readinessEnv) terminalBody(session, generation, outcome, reason string) map[string]any {
	id := executioncontract.Identity{TenantID: e.tenant, BusinessSessionID: session, RuntimeSessionID: "rt-" + generation, Generation: generation}
	body := map[string]any{
		"tenant_id": e.tenant, "stream_session_id": session, "generation": generation,
		"terminal_record_id": executioncontract.TerminalRecordID(id), "business_outcome": outcome, "reason_code": reason,
		"first_ai_broadcast": false, "terminal_at": time.Now().UTC().Format(time.RFC3339Nano),
	}
	if outcome == "FAILED" {
		body["failure_class"] = "runtime_lost"
	}
	return body
}

func (e *readinessEnv) businessStatus(session string) string {
	e.t.Helper()
	var status string
	if err := e.db.QueryRow(e.t.Context(), `SELECT status FROM stream_sessions WHERE id = $1`, session).Scan(&status); err != nil {
		e.t.Fatal(err)
	}
	return status
}

func TestTerminalConvergenceEndedEmergencyAndReplay(t *testing.T) {
	e := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := e.preparingSession()
	generation := e.runtimeRow(session, "stopped", true)
	e.exec(`UPDATE stream_sessions SET status = 'ending' WHERE id = $1`, session)

	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, "00000000-0000-0000-0000-000000000000", "ENDED", "merchant_emergency_end")); got.status != http.StatusConflict {
		t.Fatalf("stale generation = %+v", got)
	}
	if e.businessStatus(session) != "ending" {
		t.Fatal("a stale generation changed the business row")
	}
	for i := 0; i < 2; i++ { // the second call is the redelivery
		if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "ENDED", "merchant_emergency_end")); got.status != http.StatusOK || got.state != "ended" {
			t.Fatalf("call %d = %+v", i, got)
		}
	}
	var reason, failure *string
	var events int
	if err := e.db.QueryRow(t.Context(), `SELECT count(*), max(reason) FROM stream_session_status_events WHERE session_id = $1 AND to_status = 'ended'`, session).Scan(&events, &reason); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(t.Context(), `SELECT failure_reason FROM stream_sessions WHERE id = $1`, session).Scan(&failure); err != nil {
		t.Fatal(err)
	}
	if events != 1 || reason == nil || *reason != "merchant_emergency_end" || failure != nil && *failure != "" {
		t.Fatalf("ended events=%d reason=%v failure=%v", events, reason, failure)
	}
	// A late failure cannot rewrite ENDED; a late success cannot erase FAILED (below).
	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "FAILED", "execution_failed")); got.status != http.StatusConflict || e.businessStatus(session) != "ended" {
		t.Fatalf("late failure = %+v status=%s", got, e.businessStatus(session))
	}
}

func TestTerminalConvergenceFailedStaysFailed(t *testing.T) {
	e := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := e.preparingSession()
	generation := e.runtimeRow(session, "failed", true)
	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "FAILED", "execution_failed")); got.status != http.StatusOK || got.state != "failed" {
		t.Fatalf("failure = %+v", got)
	}
	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "ENDED", "normal_end")); got.status != http.StatusConflict || e.businessStatus(session) != "failed" {
		t.Fatalf("late success = %+v status=%s", got, e.businessStatus(session))
	}
}

func TestTerminalConvergencePreLiveCancelOnlyBeforeGoingLive(t *testing.T) {
	e := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := e.preparingSession()
	generation := e.runtimeRow(session, "stopped", true)
	e.exec(`UPDATE stream_sessions SET status = 'ending', actual_start_at = now() WHERE id = $1`, session)
	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "CANCELED", "pre_live_cancel")); got.status != http.StatusConflict || e.businessStatus(session) != "ending" {
		t.Fatalf("cancel after the stream went live = %+v", got)
	}
	e.exec(`UPDATE stream_sessions SET actual_start_at = NULL WHERE id = $1`, session)
	if got := e.do("/internal/ai/execution-terminal", true, e.terminalBody(session, generation, "CANCELED", "pre_live_cancel")); got.status != http.StatusOK || got.state != "canceled" {
		t.Fatalf("pre-live cancel = %+v", got)
	}
}

func TestTerminalConvergenceLegacyAndDefaultOff(t *testing.T) {
	on := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := on.preparingSession()
	generation := on.runtimeRow(session, "stopped", true)
	on.exec(`UPDATE stream_sessions SET status = 'ending', catalog_preparation_mode = 'legacy' WHERE id = $1`, session)
	if got := on.do("/internal/ai/execution-terminal", true, on.terminalBody(session, generation, "ENDED", "normal_end")); got.status != http.StatusConflict || on.businessStatus(session) != "ending" {
		t.Fatalf("legacy = %+v", got)
	}
	off := newReadinessEnv(t)
	session = off.preparingSession()
	generation = off.runtimeRow(session, "stopped", true)
	off.exec(`UPDATE stream_sessions SET status = 'ending' WHERE id = $1`, session)
	got, status := off.rawPost("/internal/ai/execution-terminal", off.terminalBody(session, generation, "ENDED", "normal_end"))
	if status != http.StatusServiceUnavailable || off.businessStatus(session) != "ending" {
		t.Fatalf("default off = %d %s", status, got)
	}
}

// rawPost is do() without the 5xx fatal, for the disabled-flag 503.
func (e *readinessEnv) rawPost(path string, body any) (string, int) {
	e.t.Helper()
	encoded, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.server.URL+path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", e.internal)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw), resp.StatusCode
}

// The supervisor sends runtime-failed first (FAILED, failure_reason=execution_failed, callback time);
// the convergence then records the class, the durable terminal time and the record identity, once.
func TestTerminalConvergenceAppliesDetailsAfterRuntimeFailedCallback(t *testing.T) {
	e := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := e.preparingSession()
	generation := e.runtimeRow(session, "failed", true)
	e.exec(`UPDATE stream_sessions SET status = 'failed', failure_reason = 'execution_failed', actual_end_at = now() - interval '1 hour' WHERE id = $1`, session)
	body := e.terminalBody(session, generation, "FAILED", "execution_failed")
	for i := 0; i < 2; i++ {
		if got := e.do("/internal/ai/execution-terminal", true, body); got.status != http.StatusOK || got.state != "failed" {
			t.Fatalf("call %d = %+v", i, got)
		}
	}
	var reason string
	var ended time.Time
	var events int
	if err := e.db.QueryRow(t.Context(), `SELECT failure_reason, actual_end_at FROM stream_sessions WHERE id = $1`, session).Scan(&reason, &ended); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(t.Context(), `SELECT count(*) FROM stream_session_status_events WHERE session_id = $1 AND metadata->>'terminal_record_id' = $2`, session, body["terminal_record_id"]).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if reason != "execution_failed:runtime_lost" || events != 1 || time.Since(ended) > time.Minute {
		t.Fatalf("reason=%q events=%d actual_end_at=%v", reason, events, ended)
	}
}

// Composed supervisor path through the real routes: the supervisor first sends the existing
// runtime-failed callback, then the convergence callback for the durable record.
func TestTerminalConvergenceComposedWithTheSupervisorRuntimeFailedCallback(t *testing.T) {
	e := newReadinessEnvWith(t, usecase.Options{BusinessConvergenceEnabled: true})
	session := e.preparingSession()
	generation := e.runtimeRow(session, "failed", true)
	if got := e.do("/internal/ai/runtime-failed", true, map[string]any{"tenant_id": e.tenant, "stream_session_id": session, "generation": generation, "reason": "execution_failed"}); got.status != http.StatusOK || got.state != "failed" {
		t.Fatalf("runtime-failed = %+v", got)
	}
	body := e.terminalBody(session, generation, "FAILED", "execution_failed")
	if got := e.do("/internal/ai/execution-terminal", true, body); got.status != http.StatusOK || got.state != "failed" {
		t.Fatalf("convergence = %+v", got)
	}
	var reason string
	var events int
	if err := e.db.QueryRow(t.Context(), `SELECT failure_reason FROM stream_sessions WHERE id = $1`, session).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(t.Context(), `SELECT count(*) FROM stream_session_status_events WHERE session_id = $1 AND to_status = 'failed'`, session).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if reason != "execution_failed:runtime_lost" || events != 2 {
		t.Fatalf("failure_reason=%q failed events=%d (callback + recorded record identity)", reason, events)
	}
}
