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

func (r intakeFakeRepo) IntakeProduct(context.Context, string, string) (*domain.IntakeProduct, error) {
	if !r.exists {
		return nil, nil
	}
	return &domain.IntakeProduct{Name: "Áo cotton"}, nil
}

func (r intakeFakeRepo) CommitIntakeClaims(_ context.Context, _, _, _ string, facts []domain.IntakeCommitFact) (*domain.IntakeCommitResult, error) {
	out := &domain.IntakeCommitResult{Created: []domain.IntakeCreatedClaim{}}
	for i, f := range facts {
		out.Created = append(out.Created, domain.IntakeCreatedClaim{ID: fmt.Sprintf("c%d", i), Type: f.Type, Text: f.Text})
	}
	return out, nil
}

type intakeFakeExtractor struct{}

func (intakeFakeExtractor) ExtractProductIntake(context.Context, string, domain.IntakeProduct) (*usecase.ProductIntakeExtractResult, error) {
	return &usecase.ProductIntakeExtractResult{
		Facts: []usecase.ProductIntakeFact{{Type: "feature", Text: "Vải cotton thoáng mát", Evidence: "vải cotton", Flags: []string{}}},
	}, nil
}

func intakeService() *usecase.ProductIntakeService {
	return usecase.NewProductIntakeService(intakeFakeRepo{exists: true}, intakeFakeExtractor{}, nil)
}

// serveIntake mounts the real routes behind the real WorkspaceContext at the one public path
// (/workspaces/{tenantID}/ai-runtime/products/{productID}/intake/...).
func serveIntake(svc *usecase.ProductIntakeService, roles map[string]string, action, body string) *httptest.ResponseRecorder {
	handler := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if svc != nil {
		handler.SetProductIntake(svc)
	}
	router := chi.NewRouter()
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
	path := "/workspaces/" + intakeTenantA + "/ai-runtime/products/" + intakeProductA + "/intake/" + action
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx))
	return rec
}

type intakeEnvelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code        string   `json:"code"`
		Message     string   `json:"message"`
		Indexes     []int    `json:"indexes"`
		Phrases     []string `json:"phrases"`
		RetryAfterS int      `json:"retry_after_s"`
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
		rec := serveIntake(nil, owner, action, extractBody)
		env := decodeIntakeEnvelope(t, rec)
		if rec.Code != http.StatusNotFound || env.Error == nil || env.Error.Code != "NOT_FOUND" {
			t.Fatalf("%s: got %d %s", action, rec.Code, rec.Body.String())
		}
	}
}

func TestProductIntakeIsForbiddenForOperatorAndViewer(t *testing.T) {
	for _, role := range []string{"operator", "viewer", "member"} {
		rec := serveIntake(intakeService(), map[string]string{intakeTenantA: role}, "extract", extractBody)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role %s: got %d", role, rec.Code)
		}
	}
}

func TestProductIntakeExtractIsAllowedForOwnerAndAdmin(t *testing.T) {
	for _, role := range []string{"owner", "admin"} {
		rec := serveIntake(intakeService(), map[string]string{intakeTenantA: role}, "extract", extractBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %s: got %d %s", role, rec.Code, rec.Body.String())
		}
	}
}

func TestProductIntakeExtractAnswersFactsUnderTheStandardEnvelope(t *testing.T) {
	rec := serveIntake(intakeService(), owner, "extract", extractBody)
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

func TestProductIntakeCommitAnswers201(t *testing.T) {
	rec := serveIntake(intakeService(), owner, "commit", commitBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeCommitRiskWithoutConfirmationListsTheIndexes(t *testing.T) {
	body := `{"facts":[` +
		`{"type":"feature","text":"Vải cotton thoáng mát","origin":"extracted","flags":[]},` +
		`{"type":"compliance","text":"Có chứng nhận ISO 9001","origin":"extracted","flags":["certification"]}]}`
	rec := serveIntake(intakeService(), owner, "commit", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusBadRequest || env.Error == nil || env.Error.Code != "INTAKE_RISK_NOT_CONFIRMED" || len(env.Error.Indexes) != 1 || env.Error.Indexes[0] != 1 {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeCommitServerFoundRiskIs409WithPhrases(t *testing.T) {
	// No flags from the client: the server finds the absolute wording itself.
	body := `{"facts":[{"type":"feature","text":"Rẻ nhất thị trường","origin":"manual","flags":[]}]}`
	rec := serveIntake(intakeService(), owner, "commit", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusConflict || env.Error == nil || env.Error.Code != "CLAIM_RISK_CONFIRMATION_REQUIRED" ||
		len(env.Error.Phrases) != 1 || env.Error.Phrases[0] != "Rẻ nhất" || len(env.Error.Indexes) != 1 || !strings.Contains(env.Error.Message, "«Rẻ nhất»") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	confirmed := `{"facts":[{"type":"feature","text":"Rẻ nhất thị trường","origin":"manual","flags":[],"confirmed_risk":true}]}`
	if rec := serveIntake(intakeService(), owner, "commit", confirmed); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("confirmed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeCommitRefusesAPhoneNumber(t *testing.T) {
	body := `{"facts":[{"type":"feature","text":"Gọi 0912 345 678 để đặt","origin":"manual","flags":[],"confirmed_risk":true}]}`
	rec := serveIntake(intakeService(), owner, "commit", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusBadRequest || env.Error == nil || env.Error.Code != "CLAIM_TEXT_NOT_ALLOWED" ||
		env.Error.Message != "Không ghi số điện thoại hoặc đường link vào thông tin cho người dẫn AI." ||
		len(env.Error.Indexes) != 1 || env.Error.Indexes[0] != 0 {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeExtractTooLargeBodyIs413(t *testing.T) {
	body := `{"text":"` + strings.Repeat("a", intakeExtractBodyLimit+1) + `"}`
	rec := serveIntake(intakeService(), owner, "extract", body)
	env := decodeIntakeEnvelope(t, rec)
	if rec.Code != http.StatusRequestEntityTooLarge || env.Error == nil || env.Error.Code != "INTAKE_TOO_LARGE" {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestProductIntakeUnknownJSONFieldIs400(t *testing.T) {
	rec := serveIntake(intakeService(), owner, "extract", `{"text":"Áo cotton","extra":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestProductIntakeEleventhExtractIs429WithRetryAfterHeaderAndJSONField(t *testing.T) {
	svc := intakeService()
	for i := 0; i < 10; i++ {
		if rec := serveIntake(svc, owner, "extract", extractBody); rec.Code != http.StatusOK {
			t.Fatalf("call %d: %d", i+1, rec.Code)
		}
	}
	rec := serveIntake(svc, owner, "extract", extractBody)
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
	rec := serveIntake(intakeService(), owner, "extract", extractBody)
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
	}
}

func TestNoSellableProductsIs422WithItsOwnCode(t *testing.T) {
	h := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	for name, write := range map[string]func(http.ResponseWriter, *http.Request, error){"create": h.writeError, "generate": h.writeGenerationError} {
		rec := httptest.NewRecorder()
		write(rec, httptest.NewRequest(http.MethodPost, "/", nil), domain.ErrNoSellableProducts)
		env := decodeIntakeEnvelope(t, rec)
		if rec.Code != http.StatusUnprocessableEntity || env.Error == nil || env.Error.Code != "NO_SELLABLE_PRODUCTS" ||
			env.Error.Message != "Phiên chưa có sản phẩm nào đang bán. Mở sản phẩm, đặt trạng thái Đang bán rồi lưu lại danh sách." {
			t.Fatalf("%s: got %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
