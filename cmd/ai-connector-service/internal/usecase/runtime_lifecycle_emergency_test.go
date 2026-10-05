package usecase

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

type stopRecordingControl struct {
	domain.AIRuntimeControlUsecase
	session *domain.AIRuntimeSession
	stops   int
}

func (c *stopRecordingControl) GetSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	return c.session, nil
}

func (c *stopRecordingControl) Stop(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	c.stops++
	return c.session, nil
}

// P0-FB-019 step 3: stream.session.emergency_stopped stops a P0 execution's Runtime only with the flag
// on; a legacy session and the flag-off consumer are exactly as before (the event is ignored).
func TestEmergencyStoppedStopsOnlyP0RuntimeAndOnlyWhenEnabled(t *testing.T) {
	p0 := map[string]any{"execution_contract": executioncontract.Version}
	for _, tc := range []struct {
		name     string
		enabled  bool
		metadata map[string]any
		event    string
		wantStop int
	}{
		{"flag off ignores the event", false, p0, TopicStreamEmergencyStopped, 0},
		{"flag on stops a P0 runtime", true, p0, TopicStreamEmergencyStopped, 1},
		{"flag on never touches a legacy runtime", true, map[string]any{}, TopicStreamEmergencyStopped, 0},
		{"stop_requested is unchanged for legacy with the flag on", true, map[string]any{}, TopicStreamStopRequested, 1},
		{"stop_requested is unchanged with the flag off", false, map[string]any{}, TopicStreamStopRequested, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := &stopRecordingControl{session: &domain.AIRuntimeSession{Status: domain.AIRuntimeSessionStatusActive, Metadata: tc.metadata}}
			consumer := NewRuntimeLifecycleConsumer(control, nil, RuntimeLifecycleOptions{ConsumeEmergencyStopped: tc.enabled})
			if err := consumer.Handle(context.Background(), eventbus.Event{EventType: tc.event, TenantID: "t", SessionID: "s"}); err != nil {
				t.Fatal(err)
			}
			if control.stops != tc.wantStop {
				t.Fatalf("stops = %d, want %d", control.stops, tc.wantStop)
			}
		})
	}
}
