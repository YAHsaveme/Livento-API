package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func stateCode(err error) string {
	var s *domain.OrderStateError
	if errors.As(err, &s) {
		return s.Code
	}
	return ""
}

func TestRefundIsRefusedWhenUnitsWereUsedUnlessAcknowledgedWithAReason(t *testing.T) {
	store, claw := &fakeOrderStore{used: true}, &fakeClawbacks{minutes: 250_000, photo: 20, video: 1}
	admin := NewOrderAdmin(store, claw)
	if _, err := admin.Refund(context.Background(), refundIn); stateCode(err) != domain.RefundUnitsAlreadyUsed || claw.minuteCalls+claw.walletCalls != 0 || store.refund != nil {
		t.Fatalf("used units must be refused before anything is recorded or clawed back: %v", err)
	}
	// override without a (long enough) reason is refused, nothing recorded
	for _, reason := range []string{"r", "123456789", "         x"} {
		in := refundIn
		in.AcknowledgeUsedUnits, in.Reason = true, reason
		if _, err := admin.Refund(context.Background(), in); !errors.Is(err, domain.ErrRefundOverrideReason) || store.refund != nil {
			t.Fatalf("reason %q: %v", reason, err)
		}
	}
	in := refundIn
	in.AcknowledgeUsedUnits, in.Reason, in.ProviderReference = true, "khach da dung 5 anh, dong y hoan", "BANK-77"
	out, err := admin.Refund(context.Background(), in)
	if err != nil || out.State != domain.OrderRefunded || !out.Partial || len(store.begun) != 1 || !store.begun[0].AcknowledgeUsedUnits || store.begun[0].ProviderReference != "BANK-77" {
		t.Fatalf("override: %+v %v", out, err)
	}
}

func TestRefundIsRefusedWhileAMediaOrderIsOpenEvenWithTheOverride(t *testing.T) {
	store, claw := &fakeOrderStore{used: true, mediaOpen: true}, &fakeClawbacks{minutes: 1, photo: 1, video: 1}
	in := refundIn
	in.Reason = "operator override with a long reason"
	for _, ack := range []bool{false, true} {
		in.AcknowledgeUsedUnits = ack
		if _, err := NewOrderAdmin(store, claw).Refund(context.Background(), in); stateCode(err) != domain.RefundMediaOrderOpen || claw.minuteCalls+claw.walletCalls != 0 {
			t.Fatalf("ack=%v: %v", ack, err)
		}
	}
}

func TestRefundReplayStaysIdempotentEvenIfUnitsGotUsedMeanwhile(t *testing.T) {
	store, claw := &fakeOrderStore{}, &fakeClawbacks{minutes: 600_000, photo: 20, video: 2}
	admin := NewOrderAdmin(store, claw)
	if _, err := admin.Refund(context.Background(), refundIn); err != nil {
		t.Fatal(err)
	}
	store.used, store.mediaOpen = true, true
	again, err := admin.Refund(context.Background(), refundIn)
	if err != nil || !again.Replayed || again.State != domain.OrderRefunded {
		t.Fatalf("replay: %+v %v", again, err)
	}
}
