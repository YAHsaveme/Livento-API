package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/cmd/tenant-service/internal/usecase"
)

func TestProfileEndpoints(t *testing.T) {
	var saved *domain.UpdateProfileRequest
	uc := &fakeTenantUsecase{
		getProfileFn: func(context.Context, string, string) (*domain.TenantProfile, error) {
			return &domain.TenantProfile{TenantID: "tenant-1", LegalName: "Livento"}, nil
		},
		updateProfileFn: func(_ context.Context, _, _ string, req *domain.UpdateProfileRequest) (*domain.TenantProfile, error) {
			if req.TaxID == "bad" {
				return nil, usecase.ErrInvalidProfile
			}
			saved = req
			return &domain.TenantProfile{TenantID: "tenant-1", LegalName: req.LegalName}, nil
		},
		listAuditFn: func(_ context.Context, _, _ string, limit int, before string) ([]*domain.AuditEvent, error) {
			if limit != 5 || before != "abc" {
				t.Fatalf("query not forwarded: %d %q", limit, before)
			}
			return []*domain.AuditEvent{{ID: "e1", Action: "profile.update", ChangedFields: []string{"phone"}}}, nil
		},
	}
	router := tenantRouter(uc)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(method, path, body))
		return rec
	}

	if rec := do(http.MethodGet, "/workspaces/tenant-1/profile", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Livento") {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPut, "/workspaces/tenant-1/profile", `{"legal_name":"Livento","phone":"0901234567"}`); rec.Code != http.StatusOK || saved == nil || saved.Phone != "0901234567" {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPut, "/workspaces/tenant-1/profile", `{"legal_name":"x","tenant_id":"other"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field must be refused: %d", rec.Code)
	}
	if rec := do(http.MethodPut, "/workspaces/tenant-1/profile", `{"tax_id":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a validation error is a 400: %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/workspaces/tenant-1/audit-events?limit=5&before=abc", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "profile.update") {
		t.Fatalf("audit: %d %s", rec.Code, rec.Body.String())
	}
}
