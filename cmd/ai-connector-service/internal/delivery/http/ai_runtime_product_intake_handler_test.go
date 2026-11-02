package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

const (
	intakeTenantA  = "11111111-1111-4111-8111-111111111111"
	intakeProductA = "33333333-3333-4333-8333-333333333333"
)

type intakeFakeRepo struct{ exists bool }

func (r intakeFakeRepo) ProductExists(context.Context, string, string) (bool, error) {
	return r.exists, nil
}

func (r intakeFakeRepo) CommitIntakeClaims(_ context.Context, _, _, _ string, facts []domain.IntakeCommitFact) (*domain.IntakeCommitResult, error) {
	out := &domain.IntakeCommitResult{Created: []domain.IntakeCreatedClaim{}}
	for i, f := range facts {
		out.Created = append(out.Created, domain.IntakeCreatedClaim{ID: fmt.Sprintf("c%d", i), Type: f.Type, Text: f.Text})
	}
	return out, nil
}

type intakeFakeExtractor struct{}

func (intakeFakeExtractor) ExtractProductIntake(context.Context, string) (*usecase.ProductIntakeExtractResult, error) {
	return &usecase.ProductIntakeExtractResult{
		Facts: []usecase.ProductIntakeFact{{Type: "feature", Text: "Vải cotton thoáng mát", Evidence: "vải cotton", Flags: []string{}}},
	}, nil
}

func intakeService() *usecase.ProductIntakeService {
	return usecase.NewProductIntakeService(intakeFakeRepo{exists: true}, intakeFakeExtractor{}, nil)
}

// serveIntake mounts the real routes behind the real WorkspaceContext at the public path or at the ai-runtime path.
func serveIntake(svc *usecase.ProductIntakeService, roles map[string]string, aiRuntimePrefix bool, action, body string) *httptest.ResponseRecorder {
	handler := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if svc != nil {
		handler.SetProductIntake(svc)
	}
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/products/{productID}/intake", func(r chi.Router) {
		r.Use(middleware.WorkspaceContext)
		handler.RegisterProductIntakeRoutes(r)
	})
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) {
		r.Use(middleware.WorkspaceContext)
		handler.RegisterRoutes(r)
	})
	tenants := make([]string, 0, len(roles))
	for id := range roles {
		tenants = append(tenants, id)
	}
	ctx := context.WithValue(context.Background(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantIDsKey, tenants)
	ctx = context.WithValue(ctx, middleware.TenantRolesKey, roles)
	path := "/workspaces/" + intakeTenantA + "/products/" + intakeProductA + "/intake/" + action
	if aiRuntimePrefix {
		path = "/workspaces/" + intakeTenantA + "/ai-runtime/products/" + intakeProductA + "/intake/" + action
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx))
	return rec
}

type intakeEnvelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code        string `json:"code"`
		Indexes     []int  `json:"indexes"`
		RetryAfterS int    `json:"retry_after_s"`
	} `json:"error"`
}

func decodeIntakeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) intakeEnvelope {
	t.Helper()
	var env intakeEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("not JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return env
}

var owner = map[string]string{intakeTenantA: "owner"}

const extractBody = `{"text":"Áo cotton thoáng mát"}`
const commitBody = `{"facts":[{"type":"feature","text":"Vải cotton thoáng mát","origin":"extracted","flags":[],"confirmed_risk":false}]}`

func TestProductIntakeRoutesAreNotFoundWhenTheFlagIsOff(t *testing.T) {
	for _, action := range []string{"extract", "commit"} {
		for _, aiRuntime := range []bool{false, true} {
			rec := serveIntake(nil, owner, aiRuntime, action, extractBody)
			env := decodeIntakeEnvelope(t, rec)
			if rec.Code != http.StatusNotFound || env.Error == nil || env.Error.Code != "NOT_FOUND" {
				t.Fatalf("%s aiRuntime=%v: got %d %s", action, aiRuntime, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestProductIntakeIsForbiddenForOperatorAndViewer(t *testing.T) {
	for _, role := range []string{"operator", "viewer", "member"} {
		rec := serveIntake(intakeService(), map[string]string{intakeTenantA: role}, false, "extract", extractBody)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role %s: got %d", role, rec.Code)
		}
	}
}

func TestProductIntakeExtractIsAllowedForOwnerAndAdmin(t *testing.T) {
	for _, role := range []string{"owner", "admin"} {
		rec := serveIntake(intakeService(), map[string]string{intakeTenantA: role}, false, "extract", extractBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %s: got %d %s", role, rec.Code, rec.Body.String())
		}
	}
}

func TestProductIntakeExtractAnswersFactsUnderTheStandardEnvelope(t *testing.T) {
	rec := serveIntake(intakeService(), owner, false, "extract", extractBody)
	var data struct {
		Facts []struct {
			Index int    `json:"index"`
			Type  string `json:"type"`
		} `json:"facts"`
	}
	env := decodeIntakeEnvelope(t, rec)
	if err := json.Unmarshal(env.Data, &data); err != nil || !env.Success || len(data.Facts) != 1 || data.Facts[0].Type != "feature" {
		t.Fatalf("got %s", rec.Body.String())
	}
}

func TestProductIntakeAlsoWorksUnderTheAIRuntimePrefix(t *testing.T) {
	rec := serveIntake(intakeService(), owner, true, "extract", extractBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeCommitAnswers201(t *testing.T) {
	rec := serveIntake(intakeService(), owner, false, "commit", commitBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeCommitRiskWithoutConfirmationListsTheIndexes(t *testing.T) {
	body := `{"facts":[` +
		`{"type":"feature","text":"Vải cotton thoáng mát","origin":"extracted","flags":[]},` +
		`{"type":"compliance","text":"Có chứng nhận ISO 9001","origin":"extracted","flags":["certification"]}]}`
	rec := serveIntake(intakeService(), owner, false, "commit", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusBadRequest || env.Error == nil || env.Error.Code != "INTAKE_RISK_NOT_CONFIRMED" || len(env.Error.Indexes) != 1 || env.Error.Indexes[0] != 1 {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeExtractTooLargeBodyIs413(t *testing.T) {
	body := `{"text":"` + strings.Repeat("a", intakeExtractBodyLimit+1) + `"}`
	rec := serveIntake(intakeService(), owner, false, "extract", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusRequestEntityTooLarge || env.Error == nil || env.Error.Code != "INTAKE_TOO_LARGE" {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeUnknownJSONFieldIs400(t *testing.T) {
	rec := serveIntake(intakeService(), owner, false, "extract", `{"text":"Áo cotton","extra":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestProductIntakeEleventhExtractIs429WithRetryAfterHeaderAndJSONField(t *testing.T) {
	svc := intakeService()
	for i := 0; i < 10; i++ {
		if rec := serveIntake(svc, owner, false, "extract", extractBody); rec.Code != http.StatusOK {
			t.Fatalf("call %d: %d", i+1, rec.Code)
		}
	}
	rec := serveIntake(svc, owner, false, "extract", extractBody)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusTooManyRequests || env.Error == nil || env.Error.Code != "INTAKE_RATE_LIMITED" {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	header := rec.Header().Get("Retry-After")
	if header == "" || env.Error.RetryAfterS <= 0 || fmt.Sprint(env.Error.RetryAfterS) != header {
		t.Fatalf("Retry-After header %q and retry_after_s %d must agree", header, env.Error.RetryAfterS)
	}
}

func TestProductIntakeResponsesAreNotCached(t *testing.T) {
	rec := serveIntake(intakeService(), owner, false, "extract", extractBody)
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
	}
}
