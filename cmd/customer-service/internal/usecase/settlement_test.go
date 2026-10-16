package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type fakeRepo struct {
	domain.Repository // unimplemented methods panic: a test must not reach them

	plan           *domain.ServicePlan
	existing       *domain.PaymentOrder
	created        *domain.PaymentOrder
	setCheckout    [2]string
	applyResult    *domain.SettlementResult
	applyErr       error
	applyCalls     int
	claim          *domain.PaymentOrder
	claimErr       error
	granted        []string
	attempts       []attempt
	resetCalls     int
	resetErr       error
	expireCalls    int
	payosCodeCalls int
}

type attempt struct {
	failed bool
	next   time.Time
}

func (f *fakeRepo) CheckTenantMembership(context.Context, string, string) (bool, error) {
	return true, nil
}
func (f *fakeRepo) GetPaymentOrderByIdempotency(context.Context, string, string) (*domain.PaymentOrder, error) {
	if f.existing != nil {
		return f.existing, nil
	}
	return nil, domain.ErrNotFound
}
func (f *fakeRepo) GetActivePlanByCode(context.Context, string) (*domain.ServicePlan, error) {
	return f.plan, nil
}
func (f *fakeRepo) NextPayOSOrderCode(context.Context) (int64, error) {
	f.payosCodeCalls++
	return 100000001, nil
}
func (f *fakeRepo) CreatePaymentOrder(_ context.Context, o *domain.PaymentOrder) error {
	copy := *o
	f.created = &copy
	return nil
}
func (f *fakeRepo) SetPaymentFailed(context.Context, string) error { return nil }
func (f *fakeRepo) SetPaymentCheckout(_ context.Context, _ string, url, link string) error {
	f.setCheckout = [2]string{url, link}
	return nil
}
func (f *fakeRepo) ApplyPaymentCallback(context.Context, domain.PaymentCallback) (*domain.SettlementResult, error) {
	f.applyCalls++
	return f.applyResult, f.applyErr
}
func (f *fakeRepo) ClaimCreditGrant(context.Context, string, time.Duration) (*domain.PaymentOrder, error) {
	return f.claim, f.claimErr
}
func (f *fakeRepo) MarkCreditGranted(_ context.Context, id string) error {
	f.granted = append(f.granted, id)
	return nil
}
func (f *fakeRepo) MarkCreditGrantAttempt(_ context.Context, _ string, failed bool, next time.Time) error {
	f.attempts = append(f.attempts, attempt{failed, next})
	return nil
}
func (f *fakeRepo) ResetCreditGrantForRetry(context.Context, string) error {
	f.resetCalls++
	return f.resetErr
}
func (f *fakeRepo) ExpirePendingOrders(context.Context, time.Time) (int64, error) {
	f.expireCalls++
	return 0, nil
}

type fakeProvider struct {
	enabled   bool
	callback  *domain.PaymentCallback
	lookup    *domain.PaymentLookupResult
	lookupErr error
	lastReq   domain.PaymentRequest
}

func (p *fakeProvider) Enabled() bool { return p.enabled }
func (p *fakeProvider) CreateCheckout(_ context.Context, r domain.PaymentRequest) (domain.CheckoutLink, error) {
	p.lastReq = r
	return domain.CheckoutLink{URL: "https://pay.example/x", PaymentLinkID: "link-1"}, nil
}
func (p *fakeProvider) ParseAndVerifyCallback([]byte) (*domain.PaymentCallback, error) {
	return p.callback, nil
}
func (p *fakeProvider) LookupPayment(context.Context, string) (*domain.PaymentLookupResult, error) {
	return p.lookup, p.lookupErr
}

// momoLike has no lookup capability (it does not implement domain.PaymentLookup), like the MoMo adapter.
type momoLike struct {
	enabled  bool
	callback *domain.PaymentCallback
}

func (p *momoLike) Enabled() bool { return p.enabled }
func (p *momoLike) CreateCheckout(context.Context, domain.PaymentRequest) (domain.CheckoutLink, error) {
	return domain.CheckoutLink{URL: "https://pay.example/momo"}, nil
}
func (p *momoLike) ParseAndVerifyCallback([]byte) (*domain.PaymentCallback, error) {
	return p.callback, nil
}

type fakeGranter struct {
	requests []domain.CreditGrantRequest
	err      error
}

func (g *fakeGranter) Grant(_ context.Context, r domain.CreditGrantRequest) (bool, error) {
	g.requests = append(g.requests, r)
	return false, g.err
}

func newTestUsecase(repo *fakeRepo, providers map[string]domain.PaymentProvider, cfg Config) *CustomerUsecase {
	if cfg.PublicWebURL == "" {
		cfg.PublicWebURL = "https://app.example"
		cfg.PublicAPIURL = "https://api.example"
	}
	return NewCustomerUsecase(repo, nil, providers, nil, cfg)
}

func minutes(v int) *int { return &v }

func checkoutPlan(m *int) *domain.ServicePlan {
	return &domain.ServicePlan{ID: uuid.NewString(), Code: "month", Name: "Month", AmountVND: 100_000, CheckoutEnabled: true, CatalogVersion: 3, LiveCreditMinutes: m}
}

func checkout(t *testing.T, u *CustomerUsecase, provider string) error {
	t.Helper()
	_, err := u.CreateCheckout(context.Background(), uuid.NewString(), uuid.NewString(), "idem-key-12345", CheckoutInput{PlanCode: "month", Provider: provider})
	return err
}

func TestCheckoutFreezesTheCreditAndUsesAnIntegerCodeForPayOS(t *testing.T) {
	repo := &fakeRepo{plan: checkoutPlan(minutes(60))}
	payos := &fakeProvider{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderPayOS: payos}, Config{
		CheckoutProviders: map[string]bool{domain.PaymentProviderPayOS: true},
	})
	if err := checkout(t, u, "payos"); err != nil {
		t.Fatal(err)
	}
	o := repo.created
	if o.CreditGrantMS != 3_600_000 || o.GrantKey != "order:"+o.ID || o.GrantReason != "plan purchase: month" || o.PlanCatalogVersion != 3 {
		t.Fatalf("credit, key and reason are frozen on the order at checkout: %+v", o)
	}
	if o.ProviderOrderID != "100000001" || payos.lastReq.OrderID != "100000001" {
		t.Fatalf("PayOS needs an integer orderCode from the sequence: %q / %q", o.ProviderOrderID, payos.lastReq.OrderID)
	}
	if payos.lastReq.CancelURL == "" || payos.lastReq.ExpiresAt.IsZero() || repo.setCheckout != [2]string{"https://pay.example/x", "link-1"} {
		t.Fatalf("cancel url, expiry and payment link id are carried: %+v %v", payos.lastReq, repo.setCheckout)
	}
}

func TestCheckoutOfAPlanWithoutCreditFreezesNothingAndMoMoKeepsItsOpaqueId(t *testing.T) {
	repo := &fakeRepo{plan: checkoutPlan(nil)}
	momo := &momoLike{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, Config{})
	if err := checkout(t, u, ""); err != nil {
		t.Fatal(err)
	}
	if repo.created.CreditGrantMS != 0 || repo.created.GrantKey != "" || repo.payosCodeCalls != 0 || len(repo.created.ProviderOrderID) < 10 {
		t.Fatalf("%+v", repo.created)
	}
}

func TestDisablingAProviderStopsNewCheckoutsButNotItsCallbacks(t *testing.T) {
	order := &domain.PaymentOrder{ID: uuid.NewString(), CreditGrantStatus: domain.CreditGrantNone}
	repo := &fakeRepo{plan: checkoutPlan(minutes(5)), applyResult: &domain.SettlementResult{Order: order, Settled: true}}
	payos := &fakeProvider{enabled: true,
		callback: &domain.PaymentCallback{Provider: "payos", ProviderOrderID: "1", AmountVND: 100_000},
		lookup:   &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderPayOS: payos}, Config{
		CheckoutProviders: map[string]bool{domain.PaymentProviderPayOS: false}, // PAYOS_ENABLED=false
	})
	if err := checkout(t, u, "payos"); !errors.Is(err, domain.ErrProviderDisabled) {
		t.Fatalf("a switched-off provider creates no new checkout: %v", err)
	}
	if _, err := u.HandleCallback(context.Background(), "payos", []byte(`{}`)); err != nil || repo.applyCalls != 1 {
		t.Fatalf("but a payment for a link that was already issued is still settled: %v calls=%d", err, repo.applyCalls)
	}
}

func TestASuccessCallbackIsConfirmedWithTheProviderBeforeItSettles(t *testing.T) {
	cbk := &domain.PaymentCallback{Provider: "payos", ProviderOrderID: "7", AmountVND: 100_000, ResultCode: 0}
	for name, tc := range map[string]struct {
		lookup *domain.PaymentLookupResult
		err    error
	}{
		"provider says not paid":  {lookup: &domain.PaymentLookupResult{Paid: false, AmountVND: 100_000}},
		"provider says other sum": {lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 5_000}},
		"lookup fails":            {err: errors.New("network")},
	} {
		repo := &fakeRepo{applyResult: &domain.SettlementResult{Order: &domain.PaymentOrder{}}}
		u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": &fakeProvider{enabled: true, callback: cbk, lookup: tc.lookup, lookupErr: tc.err}}, Config{})
		if _, err := u.HandleCallback(context.Background(), "payos", nil); !errors.Is(err, domain.ErrPaymentUnconfirmed) || repo.applyCalls != 0 {
			t.Fatalf("%s: an unconfirmed success must not settle (and the provider may retry): err=%v calls=%d", name, err, repo.applyCalls)
		}
	}
	// A failure event needs no confirmation.
	failed := &domain.PaymentCallback{Provider: "payos", ProviderOrderID: "7", AmountVND: 100_000, ResultCode: 1}
	repo := &fakeRepo{applyResult: &domain.SettlementResult{Order: &domain.PaymentOrder{}}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": &fakeProvider{enabled: true, callback: failed, lookupErr: errors.New("must not be called")}}, Config{})
	if _, err := u.HandleCallback(context.Background(), "payos", nil); err != nil || repo.applyCalls != 1 {
		t.Fatalf("%v %d", err, repo.applyCalls)
	}
}

func TestACallbackForNoOrderIsIgnoredForPayOSButNotFoundForMoMo(t *testing.T) {
	good := &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000}
	cbk := &domain.PaymentCallback{ProviderOrderID: "123", AmountVND: 100_000}
	repo := &fakeRepo{applyErr: domain.ErrNotFound}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{
		"payos": &fakeProvider{enabled: true, callback: cbk, lookup: good},
		"momo":  &momoLike{enabled: true, callback: cbk},
	}, Config{})
	if _, err := u.HandleCallback(context.Background(), "payos", nil); !errors.Is(err, domain.ErrIgnoredCallback) {
		t.Fatalf("the PayOS registration probe is acknowledged without effect: %v", err)
	}
	if _, err := u.HandleCallback(context.Background(), "momo", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an unknown MoMo order stays a 404: %v", err)
	}
	if _, err := u.HandleCallback(context.Background(), "stripe", nil); !errors.Is(err, domain.ErrProviderDisabled) {
		t.Fatalf("%v", err)
	}
}

func pendingOrder(attempts int) *domain.PaymentOrder {
	id := uuid.NewString()
	return &domain.PaymentOrder{ID: id, TenantID: uuid.NewString(), CreditGrantMS: 600_000, GrantKey: "order:" + id,
		GrantReason: "plan purchase: month", CreditGrantStatus: domain.CreditGrantPending, CreditGrantAttempts: attempts}
}

func TestSettlementDeliversTheFrozenGrantAndMarksIt(t *testing.T) {
	order := pendingOrder(0)
	repo := &fakeRepo{claim: order, applyResult: &domain.SettlementResult{Order: order, Settled: true}}
	granter := &fakeGranter{}
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{AmountVND: 1}, lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 1}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": prov}, Config{}).WithCreditGranter(granter)
	if _, err := u.HandleCallback(context.Background(), "payos", nil); err != nil {
		t.Fatal(err)
	}
	if len(granter.requests) != 1 || granter.requests[0].Key != order.GrantKey || granter.requests[0].AmountMS != 600_000 ||
		granter.requests[0].Actor != "system:payment" || granter.requests[0].OrderID != order.ID || granter.requests[0].Reason != order.GrantReason {
		t.Fatalf("the grant carries exactly the frozen payload: %+v", granter.requests)
	}
	if len(repo.granted) != 1 || repo.granted[0] != order.ID || len(repo.attempts) != 0 {
		t.Fatalf("granted is recorded once: %v %v", repo.granted, repo.attempts)
	}
}

func TestEventsAfterSettlementNeverGrantAgain(t *testing.T) {
	order := pendingOrder(0)
	repo := &fakeRepo{claim: order, applyResult: &domain.SettlementResult{Order: order, Settled: false}}
	granter := &fakeGranter{}
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{AmountVND: 1}, lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 1}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": prov}, Config{}).WithCreditGranter(granter)
	if _, err := u.HandleCallback(context.Background(), "payos", nil); err != nil || len(granter.requests) != 0 {
		t.Fatalf("only the call that settled the order delivers credit: %v %v", err, granter.requests)
	}
}

func TestAFailedGrantIsRetriedWithBackoffThenParked(t *testing.T) {
	granter := &fakeGranter{err: errors.New("usage-service down")}
	u := newTestUsecase(&fakeRepo{}, nil, Config{GrantMaxAttempts: 3, GrantRetryBase: 30 * time.Second, GrantRetryMax: time.Minute}).WithCreditGranter(granter)
	for attemptsSoFar, want := range []struct {
		failed bool
		delay  time.Duration
	}{{false, 30 * time.Second}, {false, time.Minute}, {true, time.Minute}} {
		repo := &fakeRepo{}
		u.repository = repo
		before := time.Now()
		u.deliverCredit(context.Background(), *pendingOrder(attemptsSoFar))
		if len(repo.attempts) != 1 || repo.attempts[0].failed != want.failed || len(repo.granted) != 0 {
			t.Fatalf("attempt %d: %+v granted=%v", attemptsSoFar+1, repo.attempts, repo.granted)
		}
		if d := repo.attempts[0].next.Sub(before); d < want.delay-time.Second || d > want.delay+5*time.Second {
			t.Fatalf("attempt %d: next retry in %v, want about %v (doubling, capped)", attemptsSoFar+1, d, want.delay)
		}
	}
}

func TestWithoutACreditClientNothingIsMarked(t *testing.T) {
	repo := &fakeRepo{}
	u := newTestUsecase(repo, nil, Config{})
	u.deliverCredit(context.Background(), *pendingOrder(0))
	if len(repo.granted) != 0 || len(repo.attempts) != 0 {
		t.Fatalf("the grant stays pending until the client is configured: %v %v", repo.granted, repo.attempts)
	}
}

func TestOperatorRetryResumesTheSameGrant(t *testing.T) {
	order := pendingOrder(8)
	repo := &fakeRepo{claim: order}
	granter := &fakeGranter{}
	u := newTestUsecase(repo, nil, Config{}).WithCreditGranter(granter)
	if err := u.RetryCreditGrant(context.Background(), "not-a-uuid"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("%v", err)
	}
	if err := u.RetryCreditGrant(context.Background(), order.ID); err != nil || repo.resetCalls != 1 ||
		len(granter.requests) != 1 || granter.requests[0].Key != order.GrantKey {
		t.Fatalf("the operator retry re-delivers the frozen grant under the same key: %v %+v", err, granter.requests)
	}
	repo.resetErr = domain.ErrNotFound
	if err := u.RetryCreditGrant(context.Background(), order.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("only a parked grant can be resumed: %v", err)
	}
}

func TestWorkerExpiresOrdersEvenWithoutACreditClient(t *testing.T) {
	repo := &fakeRepo{}
	u := newTestUsecase(repo, nil, Config{})
	u.workOnce(context.Background(), false)
	if repo.expireCalls != 1 {
		t.Fatal("expiry runs on every tick")
	}
}

func TestReplayOfAnExpiredOrderDoesNotReturnItsDeadLink(t *testing.T) {
	repo := &fakeRepo{plan: checkoutPlan(nil), existing: &domain.PaymentOrder{ID: uuid.NewString(), Status: domain.PaymentExpired, CheckoutURL: "https://pay.example/old"}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": &fakeProvider{enabled: true}}, Config{})
	if err := checkout(t, u, "payos"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("an expired order is not replayed: %v", err)
	}
	repo.existing.Status = domain.PaymentPending
	if err := checkout(t, u, "payos"); err != nil {
		t.Fatalf("a pending order replays its live link: %v", err)
	}
}
