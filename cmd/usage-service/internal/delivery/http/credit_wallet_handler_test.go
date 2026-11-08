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

type fakeWalletStore struct {
	err      error
	replayed bool
	grants   []usecase.CreditWalletGrant
	consumes []usecase.CreditWalletConsume
	refunds  []usecase.CreditWalletRefund
}

func (f *fakeWalletStore) Grant(_ context.Context, in usecase.CreditWalletGrant) (bool, error) {
	f.grants = append(f.grants, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Consume(_ context.Context, in usecase.CreditWalletConsume) (bool, error) {
	f.consumes = append(f.consumes, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Refund(_ context.Context, in usecase.CreditWalletRefund) (bool, error) {
	f.refunds = append(f.refunds, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Summary(context.Context, string) (usecase.CreditWalletSummary, error) {
	return usecase.CreditWalletSummary{Balance: 42, Lots: []usecase.CreditWalletLot{}}, nil
}

func walletRouter(store usecase.CreditWalletStore, secret string) http.Handler {
	h := NewCreditWalletHandler(store, secret)
	r := chi.NewRouter()
	r.Post("/g", h.Grant)
	r.Post("/c", h.Consume)
	r.Post("/r", h.Refund)
	r.Get("/t/{tenantID}/s", h.Summary)
	return r
}

func walletCall(router http.Handler, method, path, secret, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestCreditWalletRoutesRequireTheInternalSecret(t *testing.T) {
	store := &fakeWalletStore{}
	for _, tc := range []struct {
		configured, sent string
		want             int
	}{{"s3cret", "", 401}, {"s3cret", "wrong", 401}, {"", "s3cret", 503}, {"s3cret", "s3cret", 200}} {
		router := walletRouter(store, tc.configured)
		if got := walletCall(router, "POST", "/c", tc.sent, `{"tenant_id":"t","amount":5}`).Code; got != tc.want {
			t.Fatalf("configured=%q sent=%q: got %d want %d", tc.configured, tc.sent, got, tc.want)
		}
		if got := walletCall(router, "GET", "/t/x/s", tc.sent, "").Code; got != tc.want {
			t.Fatalf("summary configured=%q sent=%q: got %d want %d", tc.configured, tc.sent, got, tc.want)
		}
	}
	if len(store.consumes) != 1 {
		t.Fatalf("only the authorized call reaches the store: %d", len(store.consumes))
	}
}

func TestCreditWalletHandlerMapsDomainErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{usecase.ErrCreditWalletInvalid, 400}, {usecase.ErrCreditWalletInsufficient, 409}, {usecase.ErrCreditWalletConflict, 409},
		{usecase.ErrCreditWalletNotRefundable, 409}, {usecase.ErrCreditWalletFenced, 409}, {usecase.ErrCreditWalletNotFound, 404}, {context.DeadlineExceeded, 500},
	} {
		rec := walletCall(walletRouter(&fakeWalletStore{err: tc.err}, "k"), "POST", "/c", "k", `{"tenant_id":"t","amount":5,"request_key":"x"}`)
		if rec.Code != tc.code {
			t.Fatalf("%v: got %d want %d", tc.err, rec.Code, tc.code)
		}
	}
	if rec := walletCall(walletRouter(&fakeWalletStore{}, "k"), "POST", "/g", "k", `{"tenant_id":"t","unknown":1}`); rec.Code != 400 {
		t.Fatalf("unknown fields are refused: %d", rec.Code)
	}
}

func TestCreditWalletHandlerPassesFieldsAndReportsReplay(t *testing.T) {
	store := &fakeWalletStore{replayed: true}
	router := walletRouter(store, "k")
	rec := walletCall(router, "POST", "/g", "k", `{"tenant_id":"t1","amount":110,"grant_key":"order:1","actor_id":"system:payment","reason":"plan purchase","expires_at":"2026-12-08T00:00:00Z"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"replayed":true`) || !strings.Contains(rec.Body.String(), `"balance":42`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	g := store.grants[0]
	if g.TenantID != "t1" || g.Amount != 110 || g.Key != "order:1" || g.Actor != "system:payment" || g.ExpiresAt == nil {
		t.Fatalf("%+v", g)
	}
	walletCall(router, "POST", "/r", "k", `{"tenant_id":"t1","consume_key":"c","refund_key":"r","amount":3,"actor_id":"a","reason":"x"}`)
	if r := store.refunds[0]; r.ConsumeKey != "c" || r.Key != "r" || r.Amount != 3 {
		t.Fatalf("%+v", r)
	}
}
