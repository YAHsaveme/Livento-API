package usecase

import (
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestSupervisorLeavesLegacyStaleRowsUntouched(t *testing.T) {
	for _, status := range []string{domain.AIRuntimeSessionStatusStarting, domain.AIRuntimeSessionStatusStopping} {
		t.Run(status, func(t *testing.T) {
			r := newSupRig(t)
			r.sessions.add(&domain.AIRuntimeSession{
				ID: "00000000-0000-0000-0000-000000000002", TenantID: supTenant,
				StreamSessionID: "33333333-3333-3333-3333-333333333333", Status: status,
				UpdatedAt: r.clock.now().Add(-time.Hour), Metadata: map[string]any{"execution_generation": "legacy"},
			})
			r.scan()
			if got := r.sessions.status("33333333-3333-3333-3333-333333333333"); got != status {
				t.Fatalf("legacy %s row changed to %s", status, got)
			}
			if r.notifier.n() != 0 || r.sup.Health().StartingFailed != 0 || r.sup.Health().StoppingResumed != 0 {
				t.Fatal("legacy rows must not produce supervisor callbacks or transitions")
			}
		})
	}
}
