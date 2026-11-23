package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type fakeProducts struct {
	domain.ProductUsecase
	calls   []string
	claimIn domain.ClaimInput
	err     error
}

func (f *fakeProducts) ListProducts(context.Context, string, bool) ([]*domain.Product, error) {
	f.calls = append(f.calls, "list")
	return []*domain.Product{}, f.err
}
func (f *fakeProducts) CreateProduct(context.Context, string, string, domain.ProductInput) (*domain.Product, error) {
	f.calls = append(f.calls, "create")
	return &domain.Product{ID: "p"}, f.err
}
func (f *fakeProducts) UpdateClaim(_ context.Context, _, _, _ string, in domain.ClaimInput) (*domain.Claim, error) {
	f.calls = append(f.calls, "approve")
	f.claimIn = in
	return &domain.Claim{}, f.err
}
func (f *fakeProducts) SetSessionProducts(context.Context, string, string, []string) (*domain.SessionProducts, error) {
	f.calls = append(f.calls, "session")
	return &domain.SessionProducts{}, f.err
}
func (f *fakeProducts) GetSessionProducts(context.Context, string, string) (*domain.SessionProducts, error) {
	f.calls = append(f.calls, "session-get")
	return &domain.SessionProducts{}, f.err
}

func productRouter(u domain.ProductUsecase, role string) http.Handler {
	r := chi.NewRouter()
	r.Route("/workspaces/{tenantID}/products", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx := context.WithValue(req.Context(), middleware.UserIDKey, "user-1")
				next.ServeHTTP(w, req.WithContext(context.WithValue(ctx, middleware.TenantRoleKey, role)))
			})
		})
		NewProductHandler(r, u)
	})
	return r
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestProductRolesAreEnforced(t *testing.T) {
	const base = "/workspaces/t1/products"
	const id = "11111111-1111-4111-8111-111111111111"
	writes := []struct{ method, path, body string }{
		{"POST", base + "/", `{"name":"Áo","price_vnd":1}`},
		{"PUT", base + "/" + id, `{"price_vnd":2}`},
		{"DELETE", base + "/" + id, ``},
		{"POST", base + "/" + id + "/claims", `{"claim_text":"Một sự thật"}`},
		{"PUT", base + "/" + id + "/claims/" + id, `{"status":"approved"}`},
		{"PUT", base + "/sessions/" + id, `{"product_ids":[]}`},
	}
	for _, role := range []string{"viewer", "operator", "member", ""} {
		f := &fakeProducts{}
		h := productRouter(f, role)
		for _, w := range writes {
			if rec := do(h, w.method, w.path, w.body); rec.Code != http.StatusForbidden {
				t.Errorf("role %q %s %s = %d, want 403", role, w.method, w.path, rec.Code)
			}
		}
		if len(f.calls) != 0 {
			t.Errorf("role %q reached the usecase: %v", role, f.calls)
		}
		if rec := do(h, "GET", base+"/", ""); rec.Code != http.StatusOK {
			t.Errorf("role %q may read: %d", role, rec.Code)
		}
	}
	for _, role := range []string{"owner", "admin"} {
		h := productRouter(&fakeProducts{}, role)
		if rec := do(h, "POST", base+"/", `{"name":"Áo","price_vnd":1}`); rec.Code != http.StatusCreated {
			t.Errorf("role %q create = %d", role, rec.Code)
		}
		if rec := do(h, "PUT", base+"/"+id+"/claims/"+id, `{"status":"approved"}`); rec.Code != http.StatusOK {
			t.Errorf("role %q approve = %d", role, rec.Code)
		}
	}
}

func TestProductErrorMapping(t *testing.T) {
	const base = "/workspaces/t1/products"
	cases := map[error]int{
		domain.ErrProductNotFound: 404, domain.ErrSessionNotFound: 404, domain.ErrClaimNotFound: 404,
		domain.ErrSKUTaken: 409, domain.ErrSessionLocked: 409, domain.ErrProductInvalid: 400,
		domain.ErrProductInUse: 409, domain.ErrClaimStale: 409,
	}
	for err, want := range cases {
		if rec := do(productRouter(&fakeProducts{err: err}, "owner"), "POST", base+"/", `{"name":"Áo","price_vnd":1}`); rec.Code != want {
			t.Errorf("%v = %d, want %d", err, rec.Code, want)
		}
	}
	rec := do(productRouter(&fakeProducts{err: context.DeadlineExceeded}, "owner"), "POST", base+"/", `{"name":"Áo","price_vnd":1}`)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "deadline") {
		t.Errorf("internal errors must not leak details: %d %s", rec.Code, rec.Body.String())
	}
	h := productRouter(&fakeProducts{}, "owner")
	for _, body := range []string{`{`, `{"name":"Áo","price_vnd":1,"tenant_id":"other"}`, `{"name":"Áo","price_vnd":1} {}`, `{"name":"Áo","price_vnd":1} x`} {
		if rec := do(h, "POST", base+"/", body); rec.Code != 400 {
			t.Errorf("body %q = %d, want 400", body, rec.Code)
		}
	}
}

func TestClaimSafetyErrorEnvelopes(t *testing.T) {
	const path = "/workspaces/t1/products/11111111-1111-4111-8111-111111111111/claims/11111111-1111-4111-8111-111111111111"
	body := `{"status":"approved","expected_text":"Tốt nhất"}`
	var out struct {
		Success bool `json:"success"`
		Error   struct {
			Code    string   `json:"code"`
			Message string   `json:"message"`
			Phrases []string `json:"phrases"`
		} `json:"error"`
	}
	rec := do(productRouter(&fakeProducts{err: &domain.ClaimRiskError{Phrases: []string{"Tốt nhất"}}}, "owner"), "PUT", path, body)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusConflict || out.Success ||
		out.Error.Code != "CLAIM_RISK_CONFIRMATION_REQUIRED" || len(out.Error.Phrases) != 1 || !strings.Contains(out.Error.Message, "«Tốt nhất»") {
		t.Fatalf("risk = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	rec = do(productRouter(&fakeProducts{err: &domain.ClaimTextError{Message: "Mức giảm phải dưới 100%."}}, "owner"), "PUT", path, body)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusBadRequest ||
		out.Error.Code != "CLAIM_TEXT_NOT_ALLOWED" || out.Error.Message != "Mức giảm phải dưới 100%." {
		t.Fatalf("refusal = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	fake := &fakeProducts{}
	rec = do(productRouter(fake, "owner"), "PUT", path, `{"status":"approved","expected_text":"Tốt nhất","confirmed_risk":true}`)
	if rec.Code != http.StatusOK || !fake.claimIn.ConfirmedRisk {
		t.Fatalf("confirmation did not reach the use case: %d", rec.Code)
	}
}

func TestProductRoutesDoNotShadowSessionPaths(t *testing.T) {
	f := &fakeProducts{}
	h := productRouter(f, "owner")
	do(h, "GET", "/workspaces/t1/products/sessions/11111111-1111-4111-8111-111111111111", "")
	do(h, "PUT", "/workspaces/t1/products/sessions/11111111-1111-4111-8111-111111111111", `{"product_ids":[]}`)
	if len(f.calls) != 2 || f.calls[0] != "session-get" || f.calls[1] != "session" {
		t.Fatalf("sessions must route to the session handlers, not {productID}: %v", f.calls)
	}
}
