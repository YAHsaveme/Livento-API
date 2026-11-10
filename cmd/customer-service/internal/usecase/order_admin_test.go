package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type fakeOrderStore struct {
	refund     *domain.OrderRefund
	finishFail int // number of AdminFinishRefund calls that fail before one succeeds
	// what the wallet says about the order's grant: mimics the Postgres guard (guardRefundUse)
	used, mediaOpen bool
	begun           []domain.OrderRefundInput
}

const orderID = "11111111-1111-4111-8111-111111111111"

func (f *fakeOrderStore) AdminCancelOrder(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *fakeOrderStore) AdminBeginRefund(_ context.Context, in domain.OrderRefundInput) (domain.OrderRefund, bool, error) {
	if f.refund != nil {
		return *f.refund, true, nil
	}
	if f.mediaOpen {
		return domain.OrderRefund{}, false, &domain.OrderStateError{Code: domain.RefundMediaOrderOpen}
	}
	if f.used && !in.AcknowledgeUsedUnits {
		return domain.OrderRefund{}, false, &domain.OrderStateError{Code: domain.RefundUnitsAlreadyUsed}
	}
	f.begun = append(f.begun, in)
	f.refund = &domain.OrderRefund{OrderID: in.OrderID, TenantID: "t", GrantKey: "order:" + in.OrderID, State: domain.OrderRefundPending, AmountVND: in.AmountVND,
		Operator: in.Operator, MinutesGrantedMS: 600_000, PhotoGranted: 20, VideoGranted: 2}
	return *f.refund, false, nil
}
func (f *fakeOrderStore) AdminFinishRefund(_ context.Context, _ string, minutes, photo, video int64) (domain.OrderRefund, error) {
	if f.finishFail > 0 {
		f.finishFail--
		return *f.refund, errors.New("commit failed")
	}
	f.refund.MinutesRecoveredMS, f.refund.PhotoRecovered, f.refund.VideoRecovered = &minutes, &photo, &video
	f.refund.State = domain.OrderRefunded
	return *f.refund, nil
}

type fakeClawbacks struct {
	minutes, photo, video    int64
	failMinutes, failWallet  bool
	liveSession              bool
	kinds                    []string
	minuteCalls, walletCalls int
}

func (f *fakeClawbacks) ClawbackMinutes(context.Context, string, string, string, string) (int64, int64, error) {
	f.minuteCalls++
	if f.liveSession {
		return 0, 0, domain.ErrTenantLiveSessionActive
	}
	if f.failMinutes {
		return 0, 0, errors.New("down")
	}
	return 600_000, f.minutes, nil
}
func (f *fakeClawbacks) ClawbackWallet(_ context.Context, kind, _, _, _, _ string) (int64, int64, error) {
	f.walletCalls++
	f.kinds = append(f.kinds, kind)
	if f.failWallet {
		return 0, 0, errors.New("down")
	}
	if kind == "video" {
		return 2, f.video, nil
	}
	return 20, f.photo, nil
}

var refundIn = domain.OrderRefundInput{OrderID: orderID, Operator: "op", Reason: "r", AmountVND: 1000}

func TestRefundReportsPartialClawbackExplicitly(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 250_000, photo: 20, video: 1}
	out, err := NewOrderAdmin(store, claw).Refund(context.Background(), refundIn)
	if err != nil || out.State != domain.OrderRefunded || !out.Partial || out.Minutes.Unrecovered == nil || *out.Minutes.Unrecovered != 350_000 ||
		*out.Photo.Unrecovered != 0 || *out.Video.Unrecovered != 1 || out.Replayed || len(claw.kinds) != 2 || claw.kinds[0] != "photo" || claw.kinds[1] != "video" {
		t.Fatalf("%+v %v", out, err)
	}
	// Repeating a finished refund calls no wallet and returns the same facts.
	calls := claw.minuteCalls + claw.walletCalls
	again, err := NewOrderAdmin(store, claw).Refund(context.Background(), refundIn)
	if err != nil || !again.Replayed || claw.minuteCalls+claw.walletCalls != calls || *again.Minutes.Recovered != 250_000 {
		t.Fatalf("%+v %v", again, err)
	}
	full := &fakeClawbacks{minutes: 600_000, photo: 20, video: 2}
	if out, err := NewOrderAdmin(&fakeOrderStore{}, full).Refund(context.Background(), refundIn); err != nil || out.Partial || out.State != domain.OrderRefunded {
		t.Fatalf("full recovery is not partial: %+v %v", out, err)
	}
}

func TestRefundStaysPendingWhenTheWalletIsDownAndResumes(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 600_000, photo: 20, video: 2, failMinutes: true}
	admin := NewOrderAdmin(store, claw)
	out, err := admin.Refund(context.Background(), refundIn)
	if !IsClawbackUnavailable(err) || out.State != domain.OrderRefundPending || out.Minutes.Recovered != nil {
		t.Fatalf("down wallet: %+v %v", out, err)
	}
	claw.failMinutes = false
	out, err = admin.Refund(context.Background(), refundIn)
	if err != nil || out.State != domain.OrderRefunded || out.Partial {
		t.Fatalf("resume: %+v %v", out, err)
	}
}

// Minutes were taken back, then the unit wallet failed: the refund stays pending, and the resume replays the minute clawback
// (idempotent on the owner side) before finishing.
func TestRefundResumesAfterMinutesSucceededAndTheUnitWalletFailed(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 600_000, photo: 20, video: 2, failWallet: true}
	admin := NewOrderAdmin(store, claw)
	out, err := admin.Refund(context.Background(), refundIn)
	if !IsClawbackUnavailable(err) || out.State != domain.OrderRefundPending || claw.minuteCalls != 1 || claw.walletCalls != 1 {
		t.Fatalf("first attempt: %+v %v (%d/%d)", out, err, claw.minuteCalls, claw.walletCalls)
	}
	claw.failWallet = false
	out, err = admin.Refund(context.Background(), refundIn)
	if err != nil || out.State != domain.OrderRefunded || !out.Replayed || claw.minuteCalls != 2 || claw.walletCalls != 3 {
		t.Fatalf("resume: %+v %v (%d/%d)", out, err, claw.minuteCalls, claw.walletCalls)
	}
}

// Both clawbacks succeeded but storing the outcome failed: the refund is still pending and the resume finishes it with the same numbers.
func TestRefundResumesAfterTheFinishTransactionFailed(t *testing.T) {
	store, claw := &fakeOrderStore{finishFail: 1}, &fakeClawbacks{minutes: 600_000, photo: 20, video: 2}
	admin := NewOrderAdmin(store, claw)
	if _, err := admin.Refund(context.Background(), refundIn); err == nil || store.refund.State != domain.OrderRefundPending {
		t.Fatalf("a failed finish must surface and leave the refund pending: %v %+v", err, store.refund)
	}
	out, err := admin.Refund(context.Background(), refundIn)
	if err != nil || out.State != domain.OrderRefunded || *out.Minutes.Recovered != 600_000 || *out.Photo.Recovered != 20 || *out.Video.Recovered != 2 {
		t.Fatalf("resume: %+v %v", out, err)
	}
}

// An open session or unsettled usage refuses the minute clawback: the refund stays pending, the wallet is not touched, and the
// same command finishes once the session ended.
func TestRefundIsRefusedWhileTheTenantIsLive(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 600_000, photo: 20, video: 2, liveSession: true}
	admin := NewOrderAdmin(store, claw)
	out, err := admin.Refund(context.Background(), refundIn)
	if !errors.Is(err, domain.ErrTenantLiveSessionActive) || IsClawbackUnavailable(err) || out.State != domain.OrderRefundPending || claw.walletCalls != 0 {
		t.Fatalf("live tenant: %+v %v wallet=%d", out, err, claw.walletCalls)
	}
	claw.liveSession = false
	if out, err = admin.Refund(context.Background(), refundIn); err != nil || out.State != domain.OrderRefunded {
		t.Fatalf("after the session: %+v %v", out, err)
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
