package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

type prepareCheckManagerStub struct {
	usecase.MerchantPreparationManager
	tenant, session string
	report          *domain.PrepareCheckReport
	err             error
	bindErr         error
}

func (s *prepareCheckManagerStub) PrepareCheck(_ context.Context, tenantID, sessionID string) (*domain.PrepareCheckReport, error) {
	s.tenant, s.session = tenantID, sessionID
	return s.report, s.err
}

func (s *prepareCheckManagerStub) Bind(context.Context, string, string) (map[string]any, error) {
	return nil, s.bindErr
}

// callPrepareCheck goes through the real routes, so the operator boundary is part of what is tested.
func callPrepareCheck(handler *AIRuntimeHandler, role string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) { handler.RegisterRoutes(r) })
	req := httptest.NewRequest(http.MethodGet, "/workspaces/t1/ai-runtime/sessions/s1/prepare-check", nil)
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantRoleKey, role)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func handlerWith(manager usecase.MerchantPreparationManager) *AIRuntimeHandler {
	handler := NewAIRuntimeHandler(nil, nil)
	handler.SetMerchantPreparation(manager)
	return handler
}

func TestPrepareCheckRouteIsRegisteredAsAGet(t *testing.T) {
	router := chi.NewRouter()
	NewAIRuntimeHandler(nil, nil).RegisterRoutes(router)
	found := false
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		found = found || (method == http.MethodGet && route == "/sessions/{sessionID}/prepare-check")
		return nil
	})
	if !found {
		t.Fatal("GET /sessions/{sessionID}/prepare-check is not registered")
	}
}

func TestPrepareCheckAnswersOwnerAndAdmin(t *testing.T) {
	for _, role := range []string{"owner", "admin"} {
		t.Run(role, func(t *testing.T) {
			stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: true, Checks: []domain.PrepareCheck{{ID: "stream_status", OK: true}}}}
			if rec := callPrepareCheck(handlerWith(stub), role); rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPrepareCheckRefusesEveryOtherRole(t *testing.T) {
	for _, role := range []string{"", "viewer", "operator", "member"} {
		t.Run(role, func(t *testing.T) {
			stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: true}}
			if rec := callPrepareCheck(handlerWith(stub), role); rec.Code != http.StatusForbidden || stub.session != "" {
				t.Fatalf("status = %d, reached the use case = %v", rec.Code, stub.session != "")
			}
		})
	}
}

func TestPrepareCheckPassesTheScopeFromTheRouteNotFromTheClient(t *testing.T) {
	stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: true}}
	callPrepareCheck(handlerWith(stub), "owner")
	if stub.tenant != "t1" || stub.session != "s1" {
		t.Fatalf("tenant = %q, session = %q", stub.tenant, stub.session)
	}
}

func TestPrepareCheckReturnsTheChecksWithTheirCodesAndMessages(t *testing.T) {
	stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: false, Checks: []domain.PrepareCheck{
		{ID: "stream_status", OK: true},
		{ID: "prepare_allowed", Code: "entitlement_exhausted", Message: "Workspace đã hết phút phát trực tiếp."},
	}}}
	rec := callPrepareCheck(handlerWith(stub), "owner")
	var payload struct {
		Data struct {
			OK     bool `json:"ok"`
			Checks []struct {
				ID, Code, Message string
				OK                bool
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.OK || len(payload.Data.Checks) != 2 || payload.Data.Checks[1].Code != "entitlement_exhausted" || !strings.Contains(payload.Data.Checks[1].Message, "phút") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPrepareCheckBodyHasNoInternalFields(t *testing.T) {
	stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: true, ScriptRequired: true}}
	if rec := callPrepareCheck(handlerWith(stub), "owner"); strings.Contains(rec.Body.String(), "ScriptRequired") || strings.Contains(rec.Body.String(), "script_required") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPrepareCheckIsNeverCached(t *testing.T) {
	stub := &prepareCheckManagerStub{report: &domain.PrepareCheckReport{OK: true}}
	if rec := callPrepareCheck(handlerWith(stub), "owner"); rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestPrepareCheckOfAnUnknownStreamIsNotFound(t *testing.T) {
	stub := &prepareCheckManagerStub{err: domain.ErrAIRuntimeSessionNotFound}
	if rec := callPrepareCheck(handlerWith(stub), "owner"); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestPrepareCheckHidesAnUnexpectedErrorBehindA500(t *testing.T) {
	stub := &prepareCheckManagerStub{err: errors.New("pq: password authentication failed for user livento")}
	rec := callPrepareCheck(handlerWith(stub), "owner")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPrepareCheckWithoutMerchantPreparationIsDisabled(t *testing.T) {
	if rec := callPrepareCheck(NewAIRuntimeHandler(nil, nil), "owner"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestPrepareCheckWithAManagerThatCannotCheckIsNotImplemented(t *testing.T) {
	if rec := callPrepareCheck(handlerWith(&generationManagerStub{}), "owner"); rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestBindOfAScriptWhoseFactsChangedIsAConflictWithItsOwnCode(t *testing.T) {
	handler := handlerWith(&prepareCheckManagerStub{bindErr: domain.ErrMerchantFactsChanged})
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) { handler.RegisterRoutes(r) })
	req := httptest.NewRequest(http.MethodPost, "/workspaces/t1/ai-runtime/sessions/s1/merchant-preparation/bind", nil)
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantRoleKey, "owner")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "MERCHANT_FACTS_CHANGED") {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAuthoringRefusalOfAnEndedStreamIsAConflict(t *testing.T) {
	stub := &generationManagerStub{err: domain.ErrAIRuntimeInvalidTransition}
	if rec := callGeneration(t, stub, http.MethodPost, "/merchant-preparation/generate"); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d", rec.Code)
	}
}
