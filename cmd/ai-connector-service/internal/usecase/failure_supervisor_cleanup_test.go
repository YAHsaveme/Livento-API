package usecase

import (
	"context"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"testing"
	"time"
)

type cleanupPage struct {
	session *domain.AIRuntimeSession
	calls   int
}

type countingCleanupMedia struct {
	calls       int
	observation MediaHealth
}

func (m *countingCleanupMedia) MediaHealth(context.Context, executioncontract.Identity) (MediaHealth, error) {
	m.calls++
	return m.observation, nil
}

func TestCleanupUnknownBackoffRetainsPendingGaugeAndLaterRecovery(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusFailed
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
	media := &countingCleanupMedia{}
	writes := &cleanupWrites{}
	r.deps.CleanupSessions = &cleanupPage{session: session}
	r.deps.CleanupTerminals = writes
	r.deps.Media = media
	r.build()
	r.scan()
	r.scan()
	if media.calls != 1 || len(writes.ids) != 0 || r.sup.Health().FaultsOpen["cleanup_unknown"] != 1 {
		t.Fatal("unknown became success or retry spun")
	}
	r.clock.advance(time.Minute)
	media.observation.Cleanup = &MediaCleanupObservation{Status: "done", Attempts: 1, Refs: map[string]string{"egress": "absent", "platform_live": "not_published"}}
	r.scan()
	if len(writes.ids) != 1 || r.sup.Health().FaultsOpen["cleanup_unknown"] != 0 {
		t.Fatal("recovery lost")
	}
}

func (p *cleanupPage) ListCleanupRuntimeSessionsAfter(_ context.Context, after string, _ int) ([]*domain.AIRuntimeSession, error) {
	p.calls++
	if after != "" {
		return nil, nil
	}
	return []*domain.AIRuntimeSession{p.session}, nil
}

type cleanupWrites struct {
	ids    []executioncontract.Identity
	values []executioncontract.Cleanup
}

func (w *cleanupWrites) MergeTerminalCleanup(_ context.Context, id executioncontract.Identity, c executioncontract.Cleanup) (bool, error) {
	w.ids = append(w.ids, id)
	w.values = append(w.values, c)
	return true, nil
}

func TestCleanupMirrorSurvivesRetirementAndRestart(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusFailed
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
	pager := &cleanupPage{session: session}
	writes := &cleanupWrites{}
	r.deps.CleanupSessions = pager
	r.deps.CleanupTerminals = writes
	r.deps.Media = &supMedia{h: MediaHealth{Cleanup: &MediaCleanupObservation{Status: "done", Attempts: 2, Refs: map[string]string{"egress": "stopped", "platform_live": "ended", "media": "delegated"}}}}
	r.build()
	r.scan()
	if pager.calls != 2 || len(writes.ids) != 1 || writes.ids[0] != r.id || writes.values[0].Status != executioncontract.CleanupSucceeded || writes.values[0].Refs.Media != nil {
		t.Fatalf("retired cleanup lost: %+v", writes)
	}
	r.build()
	r.scan()
	if len(writes.ids) != 2 || r.terminals.recordCall != 0 || r.fence.ends != 0 {
		t.Fatal("restart must mirror existing terminal only")
	}
}

func TestPartialCleanupDoesNotFreezeProgressPlaceholders(t *testing.T) {
	c, final, valid := terminalMediaCleanup(MediaCleanupObservation{Status: "pending", Attempts: 1, LastErrorClass: "cleanup_retry", Refs: map[string]string{"egress": "stopped", "platform_live": "error", "media": "delegated", "livekit_room": "delegated"}})
	if !valid || final || c.Status != executioncontract.CleanupRetrying || c.Refs.Egress == nil || c.Refs.PlatformLive != nil || c.Refs.Media != nil || c.Refs.LiveKitRoom != nil {
		t.Fatalf("provisional refs frozen: %+v", c)
	}
	for _, bad := range []MediaCleanupObservation{{Status: "done"}, {Status: "unknown"}, {Status: "pending", Attempts: -1}, {Status: "pending", Attempts: 1000001}, {Status: "pending", LastErrorClass: "provider-secret"}} {
		if _, _, valid := terminalMediaCleanup(bad); valid {
			t.Fatalf("unknown accepted: %+v", bad)
		}
	}
}
