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
	grants   []usecase.UnitWalletGrant
	consumes []usecase.UnitWalletConsume
	refunds  []usecase.UnitWalletRefund
}

func (f *fakeWalletStore) Grant(_ context.Context, in usecase.UnitWalletGrant) (bool, error) {
	f.grants = append(f.grants, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Consume(_ context.Context, in usecase.UnitWalletConsume) (bool, error) {
	f.consumes = append(f.consumes, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Refund(_ context.Context, in usecase.UnitWalletRefund) (bool, error) {
	f.refunds = append(f.refunds, in)
	return f.replayed, f.err
}
func (f *fakeWalletStore) Summary(_ context.Context, _ string, kind usecase.UnitKind) (usecase.UnitWalletSummary, error) {
	if kind == usecase.UnitVideo {
		return usecase.UnitWalletSummary{Balance: 7, Lots: []usecase.UnitWalletLot{}}, nil
	}
	return usecase.UnitWalletSummary{Balance: 42, Lots: []usecase.UnitWalletLot{}}, nil
}

func walletRouter(store usecase.UnitWalletStore, secret string) http.Handler {
	h := NewUnitWalletHandler(store, secret)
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

func TestUnitWalletRoutesRequireTheInternalSecret(t *testing.T) {
	store := &fakeWalletStore{}
	for _, tc := range []struct {
		configured, sent string
		want             int
	}{{"s3cret", "", 401}, {"s3cret", "wrong", 401}, {"", "s3cret", 503}, {"s3cret", "s3cret", 200}} {
		router := walletRouter(store, tc.configured)
		if got := walletCall(router, "POST", "/c", tc.sent, `{"unit_kind":"photo","tenant_id":"t","amount":5}`).Code; got != tc.want {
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

func TestUnitWalletHandlerMapsDomainErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{usecase.ErrUnitWalletInvalid, 400}, {usecase.ErrUnitWalletInsufficient, 409}, {usecase.ErrUnitWalletConflict, 409},
		{usecase.ErrUnitWalletNotRefundable, 409}, {usecase.ErrUnitWalletFenced, 409}, {usecase.ErrUnitWalletNotFound, 404}, {context.DeadlineExceeded, 500},
	} {
		rec := walletCall(walletRouter(&fakeWalletStore{err: tc.err}, "k"), "POST", "/c", "k", `{"unit_kind":"photo","tenant_id":"t","amount":5,"request_key":"x"}`)
		if rec.Code != tc.code {
			t.Fatalf("%v: got %d want %d", tc.err, rec.Code, tc.code)
		}
	}
	if rec := walletCall(walletRouter(&fakeWalletStore{}, "k"), "POST", "/g", "k", `{"tenant_id":"t","unknown":1}`); rec.Code != 400 {
		t.Fatalf("unknown fields are refused: %d", rec.Code)
	}
}

func TestUnitWalletHandlerPassesFieldsAndReportsReplay(t *testing.T) {
	store := &fakeWalletStore{replayed: true}
	router := walletRouter(store, "k")
	rec := walletCall(router, "POST", "/g", "k", `{"unit_kind":"video","tenant_id":"t1","amount":110,"grant_key":"order:1","actor_id":"system:payment","reason":"plan purchase","expires_at":"2026-12-08T00:00:00Z"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"replayed":true`) || !strings.Contains(rec.Body.String(), `"balance":7`) || !strings.Contains(rec.Body.String(), `"unit_kind":"video"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	g := store.grants[0]
	if g.Kind != usecase.UnitVideo || g.TenantID != "t1" || g.Amount != 110 || g.Key != "order:1" || g.Actor != "system:payment" || g.ExpiresAt == nil {
		t.Fatalf("%+v", g)
	}
	walletCall(router, "POST", "/r", "k", `{"unit_kind":"video","tenant_id":"t1","consume_key":"c","refund_key":"r","amount":3,"actor_id":"a","reason":"x"}`)
	if r := store.refunds[0]; r.ConsumeKey != "c" || r.Key != "r" || r.Amount != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestUnitWalletSummaryAnswersOneBalancePerKind(t *testing.T) {
	rec := walletCall(walletRouter(&fakeWalletStore{}, "k"), "GET", "/t/x/s", "k", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"photo":{"balance":42`) || !strings.Contains(rec.Body.String(), `"video":{"balance":7`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestUnitWalletRefusesAMissingOrUnknownKindBeforeTheStore(t *testing.T) {
	// the store (fake) accepts anything; validation of the kind lives in usecase.Validate, so the real store must say invalid.
	for _, k := range []usecase.UnitKind{"", "credit", "minutes", "PHOTO"} {
		if k.Valid() {
			t.Fatalf("%q must not be a valid unit kind", k)
		}
	}
	if err := (usecase.UnitWalletConsume{Kind: "credit", TenantID: "00000000-0000-0000-0000-000000000001", Amount: 1, Key: "k", Actor: "a", Reason: "r"}).Validate(); err == nil {
		t.Fatal("a consume of an unknown kind must be invalid")
	}
}

func TestUnitWalletErrorTextNeverSaysCredit(t *testing.T) {
	for _, err := range []error{usecase.ErrUnitWalletInvalid, usecase.ErrUnitWalletInsufficient, usecase.ErrUnitWalletConflict, usecase.ErrUnitWalletNotFound, usecase.ErrUnitWalletFenced, usecase.ErrUnitWalletNotRefundable} {
		rec := walletCall(walletRouter(&fakeWalletStore{err: err}, "k"), "POST", "/c", "k", `{"unit_kind":"photo","tenant_id":"t","amount":5,"request_key":"x"}`)
		if strings.Contains(strings.ToLower(rec.Body.String()+err.Error()), "credit") {
			t.Fatalf("%v leaks the word credit: %s", err, rec.Body.String())
		}
	}
}
