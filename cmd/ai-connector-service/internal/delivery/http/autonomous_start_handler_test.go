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

type startHandlerControl struct {
	domain.AIRuntimeControlUsecase
	called                 int
	tenant, session, actor string
	expected               executioncontract.Identity
}

func (c *startHandlerControl) GetExecution(context.Context, string, string) (executioncontract.State, executioncontract.Capabilities, error) {
	return executioncontract.State{}, executioncontract.Capabilities{}, nil
}
func (c *startHandlerControl) RequestExecutionCommand(context.Context, string, string, string, string, executioncontract.Command, time.Time, string) (executioncontract.CommandOutcome, bool, error) {
	panic("start used unpinned legacy path")
}
func (c *startHandlerControl) RequestAutonomousStart(_ context.Context, tenant, session, actor string, id executioncontract.Identity) (executioncontract.CommandOutcome, bool, error) {
	c.called++
	c.tenant, c.session, c.actor, c.expected = tenant, session, actor, id
	return executioncontract.CommandOutcome{Status: "rejected", ReasonCode: "stale_binding"}, false, nil
}

func TestAutonomousStartHTTPAuthorizationAndPinnedIdentity(t *testing.T) {
	for _, scenario := range []struct {
		role, user string
		want       int
	}{{"owner", "user", 200}, {"admin", "user", 200}, {"viewer", "user", 403}, {"member", "user", 403}, {"owner", "", 401}} {
		t.Run(scenario.role+scenario.user, func(t *testing.T) {
			control := &startHandlerControl{}
			router := chi.NewRouter()
			router.Route("/workspaces/{tenantID}", func(r chi.Router) { NewAIRuntimeHandler(control, nil).RegisterRoutes(r) })
			ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, scenario.role)
			ctx = context.WithValue(ctx, middleware.UserIDKey, scenario.user)
			req := httptest.NewRequest(http.MethodPost, "/workspaces/tenant-1/sessions/business-1/execution/commands", strings.NewReader(`{"command":"start","tenant_id":"tenant-1","business_session_id":"business-1","runtime_session_id":"runtime-1","generation":"g1"}`)).WithContext(ctx)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != scenario.want {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if scenario.want != 200 {
				if control.called != 0 {
					t.Fatal("unauthorized start reached producer")
				}
				return
			}
			if control.called != 1 || control.actor != "user" || control.tenant != "tenant-1" || control.session != "business-1" || control.expected.Generation != "g1" {
				t.Fatalf("scope/actor lost: %+v", control)
			}
			if !strings.Contains(rec.Body.String(), `"status":"rejected"`) {
				t.Fatal("receipt was promoted to success")
			}
		})
	}
}
