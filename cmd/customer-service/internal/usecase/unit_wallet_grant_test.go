package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type fakeWallet struct {
	requests []domain.UnitWalletGrantRequest
	err      error
}

func (w *fakeWallet) GrantWallet(_ context.Context, r domain.UnitWalletGrantRequest) (bool, error) {
	w.requests = append(w.requests, r)
	return false, w.err
}

// A granter that implements both interfaces, like payment.UsageCreditClient.
type bothGranter struct {
	*fakeGranter
	*fakeWallet
}

func walletUsecase(repo *fakeRepo, minutesG *fakeGranter, wallet *fakeWallet) *CustomerUsecase {
	u := newTestUsecase(repo, nil, Config{})
	u.credits = minutesG
	u.wallet = wallet
	return u
}

func TestCheckoutFreezesUnitsAndKeyEvenWithoutMinutes(t *testing.T) {
	plan := checkoutPlan(nil)
	plan.PhotoUnits, plan.VideoUnits = 20, 2
	repo := &fakeRepo{plan: plan}
	momo := &momoLike{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, checkoutConfig(domain.PaymentProviderMoMo))
	if err := checkout(t, u, domain.PaymentProviderMoMo); err != nil {
		t.Fatal(err)
	}
	o := repo.created
	if o.PhotoUnits != 20 || o.VideoUnits != 2 || o.CreditGrantMS != 0 || o.GrantKey != "order:"+o.ID || o.GrantReason == "" {
		t.Fatalf("a units-only pack must freeze both unit counts and the shared grant key: %+v", o)
	}
}

func TestCheckoutRefusesADeactivatedTopup(t *testing.T) {
	plan := checkoutPlan(minutes(30))
	plan.ProductKind, plan.CheckoutEnabled = "topup", false // what migration 000101 leaves of every old top-up
	repo := &fakeRepo{plan: plan}
	momo := &momoLike{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, checkoutConfig(domain.PaymentProviderMoMo))
	if err := checkout(t, u, domain.PaymentProviderMoMo); !errors.Is(err, domain.ErrInvalidInput) || repo.created != nil {
		t.Fatalf("top-ups must not be sold: err=%v created=%+v", err, repo.created)
	}
}

func TestSettlementGrantsMinutesAndEachUnitKindWithTheSameKeyAndExpiry(t *testing.T) {
	repo, mg, w := &fakeRepo{}, &fakeGranter{}, &fakeWallet{}
	u := walletUsecase(repo, mg, w)
	paid := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	seconds := int64(2592000)
	order := domain.PaymentOrder{ID: "o1", TenantID: "t1", PaidAt: &paid, CreditValiditySeconds: &seconds,
		CreditGrantMS: 55 * 60000, PhotoUnits: 20, VideoUnits: 2, GrantKey: "order:o1", GrantReason: "plan purchase"}
	u.deliverCredit(context.Background(), order)
	if len(mg.requests) != 1 || len(w.requests) != 2 || len(repo.granted) != 1 {
		t.Fatalf("minutes + photo lot + video lot, then one mark: %d %d %v", len(mg.requests), len(w.requests), repo.granted)
	}
	want := paid.Add(30 * 24 * time.Hour)
	photo, video := w.requests[0], w.requests[1]
	if photo.Kind != "photo" || photo.Amount != 20 || video.Kind != "video" || video.Amount != 2 {
		t.Fatalf("one lot per kind with its own amount: %+v %+v", photo, video)
	}
	for _, r := range w.requests {
		if r.Key != "order:o1" || r.ExpiresAt == nil || !r.ExpiresAt.Equal(want) || !mg.requests[0].ExpiresAt.Equal(want) {
			t.Fatalf("unit grant: %+v", r)
		}
	}
}

func TestUnitsOnlyPackSkipsTheMinuteGrantAndTheEmptyKind(t *testing.T) {
	repo, mg, w := &fakeRepo{}, &fakeGranter{}, &fakeWallet{}
	u := walletUsecase(repo, mg, w)
	paid := time.Now()
	u.deliverCredit(context.Background(), domain.PaymentOrder{ID: "o2", PaidAt: &paid, PhotoUnits: 10, GrantKey: "order:o2", GrantReason: "plan purchase"})
	if len(mg.requests) != 0 || len(w.requests) != 1 || w.requests[0].Kind != "photo" || len(repo.granted) != 1 {
		t.Fatalf("a photo-only pack grants one photo lot and no video lot: %d %+v %v", len(mg.requests), w.requests, repo.granted)
	}
}

func TestWalletFailureKeepsTheOrderPendingAndRetryReplaysBothGrants(t *testing.T) {
	repo, mg, w := &fakeRepo{}, &fakeGranter{}, &fakeWallet{err: errors.New("usage down")}
	u := walletUsecase(repo, mg, w)
	paid := time.Now()
	order := domain.PaymentOrder{ID: "o3", PaidAt: &paid, CreditGrantMS: 60000, VideoUnits: 3, PhotoUnits: 5, GrantKey: "order:o3", GrantReason: "plan purchase"}
	u.deliverCredit(context.Background(), order)
	if len(repo.granted) != 0 || len(repo.attempts) != 1 {
		t.Fatalf("not marked granted, one failed attempt recorded: %v %v", repo.granted, repo.attempts)
	}
	w.err = nil
	u.deliverCredit(context.Background(), order)
	if len(repo.granted) != 1 || len(mg.requests) != 2 || len(w.requests) != 3 || mg.requests[0].Key != mg.requests[1].Key || w.requests[0].Key != w.requests[1].Key || w.requests[0].Kind != "photo" {
		t.Fatalf("the retry is the same keyed grants: %d %d %v", len(mg.requests), len(w.requests), repo.granted)
	}
}

func TestOrderWithUnitsStaysPendingWhenNoWalletClientIsConfigured(t *testing.T) {
	repo, mg := &fakeRepo{}, &fakeGranter{}
	u := newTestUsecase(repo, nil, Config{})
	u.WithCreditGranter(mg) // fakeGranter does not implement UnitWalletGranter
	paid := time.Now()
	u.deliverCredit(context.Background(), domain.PaymentOrder{ID: "o4", PaidAt: &paid, CreditGrantMS: 60000, VideoUnits: 1, GrantKey: "order:o4"})
	if len(mg.requests) != 0 || len(repo.granted) != 0 || len(repo.attempts) != 0 {
		t.Fatalf("nothing is granted or marked: %d %v %v", len(mg.requests), repo.granted, repo.attempts)
	}
	u.WithCreditGranter(bothGranter{mg, &fakeWallet{}})
	if u.wallet == nil {
		t.Fatal("a granter that also implements the wallet is picked up")
	}
}
