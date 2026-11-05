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

	plan            *domain.ServicePlan
	existing        *domain.PaymentOrder
	found           *domain.PaymentOrder // FindPaymentOrderByProvider (default: an order without a saved link)
	findErr         error
	markGrantedErr  error
	resetOperator   string
	reconcileOrders []domain.PaymentOrder
	applied         []domain.PaymentCallback
	created         *domain.PaymentOrder
	setCheckout     [2]string
	applyResult     *domain.SettlementResult
	applyErr        error
	applyCalls      int
	claim           *domain.PaymentOrder
	claimErr        error
	granted         []string
	attempts        []attempt
	resetCalls      int
	resetErr        error
	expireCalls     int
	payosCodeCalls  int
	planReads       int
	createErrs      []error // returned by successive CreatePaymentOrder calls; nil once exhausted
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
	f.planReads++
	return f.plan, nil
}
func (f *fakeRepo) NextPayOSOrderCode(context.Context) (int64, error) {
	f.payosCodeCalls++
	return 100000001, nil
}
func (f *fakeRepo) CreatePaymentOrder(_ context.Context, o *domain.PaymentOrder) error {
	if len(f.createErrs) > 0 {
		err := f.createErrs[0]
		f.createErrs = f.createErrs[1:]
		if err != nil {
			return err
		}
	}
	copy := *o
	f.created = &copy
	return nil
}
func (f *fakeRepo) FindPaymentOrderByProvider(context.Context, string, string) (*domain.PaymentOrder, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	if f.found != nil {
		return f.found, nil
	}
	return &domain.PaymentOrder{ID: uuid.NewString()}, nil
}
func (f *fakeRepo) SetPaymentFailed(context.Context, string) error { return nil }
func (f *fakeRepo) SetPaymentCheckout(_ context.Context, _ string, url, link string) error {
	f.setCheckout = [2]string{url, link}
	return nil
}
func (f *fakeRepo) ApplyPaymentCallback(_ context.Context, cb domain.PaymentCallback) (*domain.SettlementResult, error) {
	f.applyCalls++
	f.applied = append(f.applied, cb)
	return f.applyResult, f.applyErr
}
func (f *fakeRepo) ClaimOrdersToReconcile(context.Context, string, time.Duration, time.Duration, int) ([]domain.PaymentOrder, error) {
	return f.reconcileOrders, nil
}
func (f *fakeRepo) ClaimCreditGrant(context.Context, string, time.Duration) (*domain.PaymentOrder, error) {
	return f.claim, f.claimErr
}
func (f *fakeRepo) MarkCreditGranted(_ context.Context, id string) error {
	if f.markGrantedErr != nil {
		return f.markGrantedErr
	}
	f.granted = append(f.granted, id)
	return nil
}
func (f *fakeRepo) MarkCreditGrantAttempt(_ context.Context, _ string, failed bool, next time.Time) error {
	f.attempts = append(f.attempts, attempt{failed, next})
	return nil
}
func (f *fakeRepo) ResetCreditGrantForRetry(_ context.Context, _, operator string) error {
	f.resetCalls++
	f.resetOperator = operator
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

func checkoutAs(t *testing.T, u *CustomerUsecase, tenantID, userID, provider string) error {
	t.Helper()
	_, err := u.CreateCheckout(context.Background(), tenantID, userID, "idem-key-12345", CheckoutInput{PlanCode: "month", Provider: provider})
	return err
}

func checkout(t *testing.T, u *CustomerUsecase, provider string) error {
	t.Helper()
	return checkoutAs(t, u, uuid.NewString(), uuid.NewString(), provider)
}

func checkoutConfig(provider string) Config {
	return Config{
		CheckoutProviders: map[string]bool{provider: true},
		ProviderPublicConfig: map[string]domain.PaymentProviderPublicConfig{
			provider: {DisplayLabel: provider, CheckoutHostSuffixes: []string{"pay.example"}},
		},
	}
}

func TestCheckoutFreezesTheCreditAndUsesAnIntegerCodeForPayOS(t *testing.T) {
	repo := &fakeRepo{plan: checkoutPlan(minutes(60))}
	payos := &fakeProvider{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderPayOS: payos}, checkoutConfig(domain.PaymentProviderPayOS))
	if err := checkout(t, u, "payos"); err != nil {
		t.Fatal(err)
	}
	o := repo.created
	if o.CreditGrantMS != 3_600_000 || o.GrantKey != "order:"+o.ID || o.GrantReason != "plan purchase" || o.PlanCatalogVersion != 3 {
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
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, checkoutConfig(domain.PaymentProviderMoMo))
	if err := checkout(t, u, domain.PaymentProviderMoMo); err != nil {
		t.Fatal(err)
	}
	if repo.created.CreditGrantMS != 0 || repo.created.GrantKey != "" || repo.payosCodeCalls != 0 || len(repo.created.ProviderOrderID) < 10 {
		t.Fatalf("%+v", repo.created)
	}
}

// A plan edited between the read and the insert: the repository writes nothing (ErrPlanChanged) and
// checkout reads the plan again once; a second refusal is returned, never an order from two plan states.
func TestCheckoutRereadsThePlanOnceWhenItChangedBeforeTheInsert(t *testing.T) {
	repo := &fakeRepo{plan: checkoutPlan(minutes(60)), createErrs: []error{domain.ErrPlanChanged}}
	momo := &momoLike{enabled: true}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, checkoutConfig(domain.PaymentProviderMoMo))
	if err := checkout(t, u, domain.PaymentProviderMoMo); err != nil {
		t.Fatal(err)
	}
	if repo.planReads != 2 || repo.created == nil || repo.created.PlanCatalogVersion != 3 || repo.created.CreditGrantMS != 3_600_000 {
		t.Fatalf("the plan is read again and the order frozen from that read: reads=%d %+v", repo.planReads, repo.created)
	}

	again := &fakeRepo{plan: checkoutPlan(nil), createErrs: []error{domain.ErrPlanChanged, domain.ErrPlanChanged}}
	u = newTestUsecase(again, map[string]domain.PaymentProvider{domain.PaymentProviderMoMo: momo}, checkoutConfig(domain.PaymentProviderMoMo))
	if err := checkout(t, u, domain.PaymentProviderMoMo); !errors.Is(err, domain.ErrPlanChanged) || again.planReads != 2 || again.created != nil {
		t.Fatalf("only one retry: err=%v reads=%d created=%+v", err, again.planReads, again.created)
	}
}

func TestDisablingAProviderStopsNewCheckoutsButNotItsCallbacks(t *testing.T) {
	order := &domain.PaymentOrder{ID: uuid.NewString(), CreditGrantStatus: domain.CreditGrantNone}
	repo := &fakeRepo{plan: checkoutPlan(minutes(5)), applyResult: &domain.SettlementResult{Order: order, Settled: true}}
	payos := &fakeProvider{enabled: true,
		callback: &domain.PaymentCallback{Provider: "payos", ProviderOrderID: "1", AmountVND: 100_000, PaymentLinkID: "link-1"},
		lookup:   &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000, PaymentLinkID: "link-1"}}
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
	cbk := &domain.PaymentCallback{Provider: "payos", ProviderOrderID: "7", AmountVND: 100_000, ResultCode: 0, PaymentLinkID: "link-1"}
	for name, tc := range map[string]struct {
		lookup *domain.PaymentLookupResult
		err    error
	}{
		"provider says not paid":   {lookup: &domain.PaymentLookupResult{Paid: false, AmountVND: 100_000, PaymentLinkID: "link-1"}},
		"provider says other sum":  {lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 5_000, PaymentLinkID: "link-1"}},
		"provider says other link": {lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000, PaymentLinkID: "link-2"}},
		"provider reports no link": {lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000}},
		"lookup fails":             {err: errors.New("network")},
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
	good := &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000, PaymentLinkID: "l"}
	cbk := &domain.PaymentCallback{ProviderOrderID: "123", AmountVND: 100_000, PaymentLinkID: "l"}
	repo := &fakeRepo{findErr: domain.ErrNotFound}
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
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{AmountVND: 1, PaymentLinkID: "l"}, lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 1, PaymentLinkID: "l"}}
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
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{AmountVND: 1, PaymentLinkID: "l"}, lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 1, PaymentLinkID: "l"}}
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
	if err := u.RetryCreditGrant(context.Background(), "not-a-uuid", "ops:anh"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("%v", err)
	}
	if err := u.RetryCreditGrant(context.Background(), order.ID, "  "); !errors.Is(err, domain.ErrInvalidInput) || repo.resetCalls != 0 {
		t.Fatalf("a retry must name the operator: %v", err)
	}
	if err := u.RetryCreditGrant(context.Background(), order.ID, "ops:anh"); err != nil || repo.resetCalls != 1 || repo.resetOperator != "ops:anh" ||
		len(granter.requests) != 1 || granter.requests[0].Key != order.GrantKey {
		t.Fatalf("the operator retry re-delivers the frozen grant under the same key and records who asked: %v %+v", err, granter.requests)
	}
	repo.resetErr = domain.ErrNotFound
	if err := u.RetryCreditGrant(context.Background(), order.ID, "ops:anh"); !errors.Is(err, domain.ErrNotFound) {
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
	tenantID, userID := uuid.NewString(), uuid.NewString()
	repo := &fakeRepo{plan: checkoutPlan(nil), existing: &domain.PaymentOrder{ID: uuid.NewString(), TenantID: tenantID, UserID: userID, Provider: domain.PaymentProviderPayOS, Status: domain.PaymentExpired, CheckoutURL: "https://pay.example/old"}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{domain.PaymentProviderPayOS: &fakeProvider{enabled: true}}, Config{})
	if err := checkoutAs(t, u, tenantID, userID, domain.PaymentProviderPayOS); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("an expired order is not replayed: %v", err)
	}
	repo.existing.Status = domain.PaymentPending
	if err := checkoutAs(t, u, tenantID, userID, domain.PaymentProviderPayOS); err != nil {
		t.Fatalf("a pending order replays its live link: %v", err)
	}
}

func TestAnUnknownSignedProbeIsAcknowledgedWithoutAskingTheProvider(t *testing.T) {
	repo := &fakeRepo{findErr: domain.ErrNotFound}
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{ProviderOrderID: "123", AmountVND: 3000, PaymentLinkID: "l"},
		lookupErr: errors.New("PayOS does not know the sample order")}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": prov}, Config{})
	if _, err := u.HandleCallback(context.Background(), "payos", nil); !errors.Is(err, domain.ErrIgnoredCallback) || repo.applyCalls != 0 {
		t.Fatalf("the registration probe must reach the 200 acknowledgement, not a 503: %v", err)
	}
}

func TestAWebhookForAnotherPaymentLinkThanTheSavedOneIsNotConfirmed(t *testing.T) {
	repo := &fakeRepo{found: &domain.PaymentOrder{ID: uuid.NewString(), ProviderPaymentLinkID: "saved-link"}}
	prov := &fakeProvider{enabled: true, callback: &domain.PaymentCallback{ProviderOrderID: "9", AmountVND: 100_000, PaymentLinkID: "other-link"},
		lookup: &domain.PaymentLookupResult{Paid: true, AmountVND: 100_000, PaymentLinkID: "other-link"}}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": prov}, Config{})
	if _, err := u.HandleCallback(context.Background(), "payos", nil); !errors.Is(err, domain.ErrPaymentUnconfirmed) || repo.applyCalls != 0 {
		t.Fatalf("the link saved at checkout is the order's identity: %v calls=%d", err, repo.applyCalls)
	}
}

// ledgerGranter models usage-service: idempotent by key, and able to COMMIT a grant and still fail
// the caller (a timeout after the commit).
type ledgerGranter struct {
	balance     int64
	byKey       map[string]int64
	failNextAck bool
}

func (g *ledgerGranter) Grant(_ context.Context, r domain.CreditGrantRequest) (bool, error) {
	if g.byKey == nil {
		g.byKey = map[string]int64{}
	}
	replayed := false
	if _, ok := g.byKey[r.Key]; ok {
		replayed = true
	} else {
		g.byKey[r.Key] = r.AmountMS
		g.balance += r.AmountMS
	}
	if g.failNextAck {
		g.failNextAck = false
		return replayed, context.DeadlineExceeded // committed, but the caller never learns it
	}
	return replayed, nil
}

func TestACommittedGrantWhoseReplyTimedOutIsNotCreditedTwice(t *testing.T) {
	order := pendingOrder(0)
	ledger := &ledgerGranter{failNextAck: true}
	repo := &fakeRepo{}
	u := newTestUsecase(repo, nil, Config{}).WithCreditGranter(ledger)

	u.deliverCredit(context.Background(), *order) // commits, then times out
	if len(repo.granted) != 0 || len(repo.attempts) != 1 || repo.attempts[0].failed {
		t.Fatalf("a timed-out call is a retryable attempt, not a success: %v %v", repo.granted, repo.attempts)
	}
	retried := *order
	retried.CreditGrantAttempts = 1
	u.deliverCredit(context.Background(), retried) // the retry replays the same key
	if ledger.balance != order.CreditGrantMS || len(repo.granted) != 1 {
		t.Fatalf("the credit exists exactly once and is now recorded: balance=%d granted=%v", ledger.balance, repo.granted)
	}
}

func TestACrashBeforeRecordingTheGrantIsRepairedByAReplay(t *testing.T) {
	order := pendingOrder(0)
	ledger := &ledgerGranter{}
	repo := &fakeRepo{markGrantedErr: errors.New("database unavailable")}
	u := newTestUsecase(repo, nil, Config{}).WithCreditGranter(ledger)
	u.deliverCredit(context.Background(), *order) // credit committed, MarkCreditGranted fails
	if ledger.balance != order.CreditGrantMS || len(repo.granted) != 0 {
		t.Fatalf("%d %v", ledger.balance, repo.granted)
	}
	repo.markGrantedErr = nil
	u.deliverCredit(context.Background(), *order) // the worker retries later: replay, then record
	if ledger.balance != order.CreditGrantMS || len(repo.granted) != 1 {
		t.Fatalf("no second credit, and the grant is finally recorded: balance=%d granted=%v", ledger.balance, repo.granted)
	}
}

// perOrderProvider answers lookups per provider order id.
type perOrderProvider struct {
	fakeProvider
	answers map[string]*domain.PaymentLookupResult
}

func (p *perOrderProvider) LookupPayment(_ context.Context, id string) (*domain.PaymentLookupResult, error) {
	if a, ok := p.answers[id]; ok {
		return a, nil
	}
	return nil, errors.New("unknown order")
}

func TestReconciliationSettlesOnlyConfirmedPaymentsWithTheSameAmountAndLink(t *testing.T) {
	mk := func(id, link string) domain.PaymentOrder {
		return domain.PaymentOrder{ID: uuid.NewString(), ProviderOrderID: id, AmountVND: 100_000, ProviderPaymentLinkID: link, CreditGrantStatus: domain.CreditGrantPending,
			CreditGrantMS: 600_000, GrantKey: "order:" + id, GrantReason: "plan purchase: month", TenantID: uuid.NewString()}
	}
	paid, notPaid, otherSum, otherLink, unknown := mk("1", "L1"), mk("2", "L2"), mk("3", "L3"), mk("4", "L4"), mk("5", "L5")
	prov := &perOrderProvider{fakeProvider: fakeProvider{enabled: true}, answers: map[string]*domain.PaymentLookupResult{
		"1": {Paid: true, AmountVND: 100_000, PaymentLinkID: "L1", Reference: "ref-1"},
		"2": {Paid: false, AmountVND: 100_000, PaymentLinkID: "L2"},
		"3": {Paid: true, AmountVND: 5_000, PaymentLinkID: "L3"},
		"4": {Paid: true, AmountVND: 100_000, PaymentLinkID: "SOMEONE-ELSES"},
	}}
	claimed := paid
	repo := &fakeRepo{reconcileOrders: []domain.PaymentOrder{paid, notPaid, otherSum, otherLink, unknown},
		claim: &claimed, applyResult: &domain.SettlementResult{Order: &paid, Settled: true}}
	granter := &fakeGranter{}
	u := newTestUsecase(repo, map[string]domain.PaymentProvider{"payos": prov}, Config{}).WithCreditGranter(granter)
	u.reconcileOnce(context.Background())
	if len(repo.applied) != 1 {
		t.Fatalf("only the confirmed, same-amount, same-link payment settles: %+v", repo.applied)
	}
	got := repo.applied[0]
	if got.ProviderOrderID != "1" || got.EventKey != "reconcile:"+paid.ID || got.ResultCode != 0 || got.PaymentLinkID != "L1" ||
		got.ProviderTransactionID != "ref-1" || got.AmountVND != 100_000 || got.Provider != "payos" {
		t.Fatalf("the reconciliation callback carries the looked-up identity: %+v", got)
	}
	if len(granter.requests) != 1 || granter.requests[0].Key != paid.GrantKey || len(repo.granted) != 1 {
		t.Fatalf("settlement by reconciliation is followed by the frozen credit grant: %+v %v", granter.requests, repo.granted)
	}
}
