package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type replayGuardRepo struct {
	*fakeRepo
	member bool
}

func (r *replayGuardRepo) CheckTenantMembership(context.Context, string, string) (bool, error) {
	return r.member, nil
}

func TestCheckoutReplayPreservesAuthorizationAndProviderWhenDisabled(t *testing.T) {
	tenant, owner := uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		name                           string
		member                         bool
		tenant, user, provider, status string
		want                           error
	}{
		{"pending replay without providers", true, tenant, owner, "payos", domain.PaymentPending, nil},
		{"membership required", false, tenant, owner, "payos", domain.PaymentPending, domain.ErrForbidden},
		{"owner required", true, tenant, uuid.NewString(), "payos", domain.PaymentPending, domain.ErrForbidden},
		{"tenant required", true, uuid.NewString(), owner, "payos", domain.PaymentPending, domain.ErrForbidden},
		{"provider consistency", true, tenant, owner, "momo", domain.PaymentPending, domain.ErrInvalidInput},
		{"expired", true, tenant, owner, "payos", domain.PaymentExpired, domain.ErrInvalidInput},
		{"failed", true, tenant, owner, "payos", domain.PaymentFailed, domain.ErrInvalidInput},
		{"cancelled", true, tenant, owner, "payos", domain.PaymentCancelled, domain.ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &replayGuardRepo{fakeRepo: &fakeRepo{existing: &domain.PaymentOrder{ID: uuid.NewString(), TenantID: tenant, UserID: owner, Provider: "payos", Status: tc.status, CheckoutURL: "https://pay.payos.vn/web/existing"}}, member: tc.member}
			u := NewCustomerUsecase(repo, nil, nil, nil, Config{CheckoutProviders: map[string]bool{"payos": false}})
			result, err := u.CreateCheckout(context.Background(), tc.tenant, tc.user, "legacy-retry-123", CheckoutInput{PlanCode: "starter", Provider: tc.provider})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v want=%v", err, tc.want)
			}
			if tc.want == nil && result == nil {
				t.Fatal("pending replay lost existing checkout")
			}
			if repo.created != nil || repo.planReads != 0 {
				t.Fatal("replay attempted a new priced order")
			}
		})
	}
}
