package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/middleware"
)

type rescueHandlerControl struct {
	domain.AIRuntimeControlUsecase
	calls              int
	actor, generation  string
	err                error
	stopGuard, stopped int
}

func (c *rescueHandlerControl) GetExecution(context.Context, string, string) (executioncontract.State, executioncontract.Capabilities, error) {
	return executioncontract.State{}, executioncontract.Capabilities{}, nil
}

func (c *rescueHandlerControl) RequestExecutionCommand(_ context.Context, _, _, actor, id string, command executioncontract.Command, at time.Time, generation string) (executioncontract.CommandOutcome, bool, error) {
	c.calls++
	c.actor, c.generation = actor, generation
	return executioncontract.CommandOutcome{CommandRequest: executioncontract.CommandRequest{CommandID: id, Command: command, ActorID: actor, RequestedAt: at}, Status: "applied", Effect: "held_at_safe_boundary"}, false, c.err
}

func (c *rescueHandlerControl) Interrupt(context.Context, string, string) error { return c.err }

func (c *rescueHandlerControl) GuardLegacyStop(context.Context, string, string) error {
	c.stopGuard++
	return c.err
}

func (c *rescueHandlerControl) Stop(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	c.stopped++
	return &domain.AIRuntimeSession{}, nil
}

func serveRescue(control *rescueHandlerControl, role, path, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", func(r chi.Router) { NewAIRuntimeHandler(control, nil).RegisterRoutes(r) })
	ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, role)
	ctx = context.WithValue(ctx, middleware.UserIDKey, "user-1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workspaces/tenant-1/sessions/business-1"+path, strings.NewReader(body)).WithContext(ctx))
	return rec
}

const holdBody = `{"command":"hold","command_id":"hold-1","requested_at":"2026-09-30T00:00:00Z","expected_generation":"g1"}`

func TestRescueCommandHTTPAuthorizationPinningAndErrors(t *testing.T) {
	for _, role := range []string{"member", "viewer", ""} {
		control := &rescueHandlerControl{}
		if rec := serveRescue(control, role, "/execution/commands", holdBody); rec.Code != 403 || control.calls != 0 {
			t.Fatalf("%q: %d calls=%d", role, rec.Code, control.calls)
		}
	}
	control := &rescueHandlerControl{}
	rec := serveRescue(control, "owner", "/execution/commands", holdBody)
	if rec.Code != 200 || control.calls != 1 || control.actor != "user-1" || control.generation != "g1" {
		t.Fatalf("owner: %d %+v", rec.Code, control)
	}
	control = &rescueHandlerControl{}
	if rec := serveRescue(control, "admin", "/execution/commands", `{"command":"hold","command_id":"hold-1","requested_at":"2026-09-30T00:00:00Z","actor_id":"forged"}`); rec.Code != 400 || control.calls != 0 {
		t.Fatalf("body actor must be refused: %d", rec.Code)
	}
	if rec := serveRescue(control, "admin", "/execution/commands", `{"command":"hold","command_id":"hold-1","requested_at":"2026-09-30T00:00:00Z"}`); rec.Code != 400 || control.calls != 0 {
		t.Fatalf("missing expected_generation: %d", rec.Code)
	}
	control = &rescueHandlerControl{err: domain.ErrExecutionCommandConflict}
	if rec := serveRescue(control, "owner", "/execution/commands", holdBody); rec.Code != 409 || !strings.Contains(rec.Body.String(), "DUPLICATE_COMMAND_CONFLICT") {
		t.Fatalf("conflict: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLegacyFacadeOnP0ReturnsUseExecutionCommand(t *testing.T) {
	control := &rescueHandlerControl{err: domain.ErrUseExecutionCommand}
	for _, path := range []string{"/interrupt", "/stop"} {
		if rec := serveRescue(control, "owner", path, ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "USE_EXECUTION_COMMAND") {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if control.stopGuard != 1 || control.stopped != 0 {
		t.Fatalf("guarded stop reached Stop: %+v", control)
	}
	control = &rescueHandlerControl{}
	if rec := serveRescue(control, "owner", "/stop", ""); rec.Code != 200 || control.stopped != 1 {
		t.Fatalf("allowed stop: %d", rec.Code)
	}
}
