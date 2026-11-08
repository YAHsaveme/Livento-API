package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type fakeOrderStore struct {
	refund *domain.OrderRefund
}

const orderID = "11111111-1111-4111-8111-111111111111"

func (f *fakeOrderStore) AdminCancelOrder(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *fakeOrderStore) AdminBeginRefund(_ context.Context, in domain.OrderRefundInput) (domain.OrderRefund, bool, error) {
	if f.refund != nil {
		return *f.refund, true, nil
	}
	f.refund = &domain.OrderRefund{OrderID: in.OrderID, TenantID: "t", GrantKey: "order:" + in.OrderID, State: domain.OrderRefundPending, AmountVND: in.AmountVND,
		Operator: in.Operator, MinutesGrantedMS: 600_000, CreditGranted: 100}
	return *f.refund, false, nil
}
func (f *fakeOrderStore) AdminFinishRefund(_ context.Context, _ string, minutes, credit int64) (domain.OrderRefund, error) {
	f.refund.MinutesRecoveredMS, f.refund.CreditRecovered = &minutes, &credit
	f.refund.State = domain.OrderRefundedPart
	if minutes == f.refund.MinutesGrantedMS && credit == f.refund.CreditGranted {
		f.refund.State = domain.OrderRefunded
	}
	return *f.refund, nil
}

type fakeClawbacks struct {
	minutes, credit int64
	fail            bool
	calls           int
}

func (f *fakeClawbacks) ClawbackMinutes(context.Context, string, string, string, string) (int64, int64, error) {
	f.calls++
	if f.fail {
		return 0, 0, errors.New("down")
	}
	return 600_000, f.minutes, nil
}
func (f *fakeClawbacks) ClawbackWallet(context.Context, string, string, string, string) (int64, int64, error) {
	f.calls++
	return 100, f.credit, nil
}

func TestRefundReportsPartialClawbackExplicitly(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 250_000, credit: 100}
	out, err := NewOrderAdmin(store, claw).Refund(context.Background(), domain.OrderRefundInput{OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 1000})
	if err != nil || out.State != domain.OrderRefundedPart || !out.Partial || out.Minutes.Unrecovered == nil || *out.Minutes.Unrecovered != 350_000 ||
		*out.Credit.Unrecovered != 0 || out.Replayed {
		t.Fatalf("%+v %v", out, err)
	}
	// Repeating a finished refund calls no wallet and returns the same facts.
	calls := claw.calls
	again, err := NewOrderAdmin(store, claw).Refund(context.Background(), domain.OrderRefundInput{OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 1000})
	if err != nil || !again.Replayed || claw.calls != calls || *again.Minutes.Recovered != 250_000 {
		t.Fatalf("%+v %v", again, err)
	}
}

func TestRefundStaysPendingWhenTheWalletIsDownAndResumes(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 600_000, credit: 100, fail: true}
	admin := NewOrderAdmin(store, claw)
	in := domain.OrderRefundInput{OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 1000}
	out, err := admin.Refund(context.Background(), in)
	if !IsClawbackUnavailable(err) || out.State != domain.OrderRefundPending || out.Minutes.Recovered != nil {
		t.Fatalf("down wallet: %+v %v", out, err)
	}
	claw.fail = false
	out, err = admin.Refund(context.Background(), in)
	if err != nil || out.State != domain.OrderRefunded || out.Partial {
		t.Fatalf("resume: %+v %v", out, err)
	}
}

func TestOrderCommandsRefuseBadInput(t *testing.T) {
	admin := NewOrderAdmin(&fakeOrderStore{}, nil)
	for _, in := range []domain.OrderRefundInput{
		{OrderID: "x", Operator: "op", Reason: "r", AmountVND: 1}, {OrderID: orderID, Operator: "", Reason: "r", AmountVND: 1},
		{OrderID: orderID, Operator: "op", Reason: "", AmountVND: 1}, {OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 0},
		{OrderID: orderID, Operator: "op", Reason: strings.Repeat("x", 201), AmountVND: 1}, {OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 1, ProviderReference: strings.Repeat("x", 121)},
	} {
		if _, err := admin.Refund(context.Background(), in); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("%+v must be refused: %v", in, err)
		}
	}
	if _, err := admin.Cancel(context.Background(), orderID, "op", ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatal("empty cancel reason must be refused")
	}
}
