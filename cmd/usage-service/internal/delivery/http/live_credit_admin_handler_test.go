package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

type adminStub struct {
	liveCreditStub
	deduct usecase.DeductInput
	derr   error
}

func (s *adminStub) Deduct(_ context.Context, in usecase.DeductInput) (int64, bool, error) {
	s.deduct = in
	return 10, false, s.derr
}
func (s *adminStub) AdminView(context.Context, string, int) (usecase.LiveCreditAdminView, error) {
	return usecase.LiveCreditAdminView{Lots: []usecase.LiveCreditAdminLot{}, Ledger: []usecase.LiveCreditAdminEntry{}}, nil
}

func adminCall(h *LiveCreditHandler, method, path, secret, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Post("/d", h.Deduct)
	r.Get("/t/{tenantID}/v", h.AdminView)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestAdminDeductAndViewRoutesNeedTheSecretAndMapErrors(t *testing.T) {
	stub := &adminStub{}
	h := NewLiveCreditHandler(stub, "s3cret-s3cret")
	body := `{"tenant_id":"11111111-1111-4111-8111-111111111111","amount_ms":60000,"actor_id":"op","reason":"fix","deduct_key":"admin:x"}`
	if c := adminCall(h, http.MethodPost, "/d", "", body).Code; c != http.StatusUnauthorized {
		t.Fatalf("no secret: %d", c)
	}
	if c := adminCall(h, http.MethodGet, "/t/x/v", "wrong", "").Code; c != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", c)
	}
	if rec := adminCall(h, http.MethodPost, "/d", "s3cret-s3cret", body); rec.Code != 200 || stub.deduct.Key != "admin:x" || stub.deduct.AmountMS != 60000 {
		t.Fatalf("deduct: %d %s %+v", rec.Code, rec.Body, stub.deduct)
	}
	stub.derr = usecase.ErrLiveCreditInsufficient
	if rec := adminCall(h, http.MethodPost, "/d", "s3cret-s3cret", body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "LIVE_CREDIT_INSUFFICIENT") {
		t.Fatalf("insufficient: %d %s", rec.Code, rec.Body)
	}
	if c := adminCall(h, http.MethodPost, "/d", "s3cret-s3cret", `{"bogus":1}`).Code; c != 400 {
		t.Fatalf("invalid body: %d", c)
	}
	if rec := adminCall(h, http.MethodGet, "/t/11111111-1111-4111-8111-111111111111/v?limit=5", "s3cret-s3cret", ""); rec.Code != 200 {
		t.Fatalf("view: %d", rec.Code)
	}
	// an application without the optional methods answers 501, never panics
	plain := NewLiveCreditHandler(&liveCreditStub{}, "s3cret-s3cret")
	if c := adminCall(plain, http.MethodPost, "/d", "s3cret-s3cret", body).Code; c != http.StatusNotImplemented {
		t.Fatalf("unsupported: %d", c)
	}
}
