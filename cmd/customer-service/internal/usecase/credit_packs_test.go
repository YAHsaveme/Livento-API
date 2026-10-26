package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"testing"
	"time"
)

func TestCreditPackExpiryUsesPaidInstantAndSurvivesRetry(t *testing.T) {
	for _, seconds := range []int64{86400, 604800, 2592000} {
		repo := &fakeRepo{}
		granter := &fakeGranter{}
		u := newTestUsecase(repo, nil, Config{})
		u.credits = granter
		paid := time.Date(2026, 10, 25, 23, 40, 0, 0, time.FixedZone("VN", 7*3600))
		order := domain.PaymentOrder{ID: "order", PaidAt: &paid, CreditValiditySeconds: &seconds, CreditGrantMS: 1800000, GrantKey: "order:stable"}
		u.deliverCredit(context.Background(), order)
		u.deliverCredit(context.Background(), order)
		for _, r := range granter.requests {
			if r.ExpiresAt == nil || !r.ExpiresAt.Equal(paid.Add(time.Duration(seconds)*time.Second)) || r.Key != "order:stable" {
				t.Fatalf("expiry/retry: %+v", r)
			}
		}
	}
}

func TestLegacyCreditGrantPayloadRemainsUnchanged(t *testing.T) {
	repo := &fakeRepo{}
	g := &fakeGranter{}
	u := newTestUsecase(repo, nil, Config{})
	u.credits = g
	paid := time.Now()
	u.deliverCredit(context.Background(), domain.PaymentOrder{ID: "old", PaidAt: &paid})
	if g.requests[0].ExpiresAt != nil || g.requests[0].AvailableAt != nil {
		t.Fatal("legacy retries must match the original unlimited grant")
	}
}
