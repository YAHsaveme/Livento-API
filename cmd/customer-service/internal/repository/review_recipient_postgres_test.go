package repository

import (
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"testing"
	"time"
)

func TestPostgresQueuedEmailRechecksRecipient(t *testing.T) {
	for _, change := range []string{"removed", "downgraded", "disabled"} {
		t.Run(change, func(t *testing.T) {
			e := newOutboxEnv(t)
			repo := e.repo()
			id := e.seed(domain.TemplatePaymentReceived, "owner@example.test", time.Now().Add(-time.Minute))
			e.isolate(id)
			rows, err := repo.ClaimDueEmails(t.Context(), time.Now(), time.Minute, 1)
			if err != nil || len(rows) != 1 {
				t.Fatalf("claim: %v", err)
			}
			if ok, err := repo.IsClaimValid(t.Context(), id, rows[0].Attempts); err != nil || !ok {
				t.Fatalf("before revoke: %v/%v", ok, err)
			}
			switch change {
			case "removed":
				e.exec(`DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, e.tenant, e.user)
			case "downgraded":
				e.exec(`UPDATE tenant_members SET role='viewer' WHERE tenant_id=$1 AND user_id=$2`, e.tenant, e.user)
			case "disabled":
				e.exec(`UPDATE users SET is_active=false WHERE id=$1`, e.user)
			}
			if ok, err := repo.IsClaimValid(t.Context(), id, rows[0].Attempts); err != nil || ok {
				t.Fatalf("revoked recipient accepted: %v/%v", ok, err)
			}
			if e.row(id).Status != domain.SystemEmailCancelled {
				t.Fatal("unauthorized mail must be cancelled")
			}
		})
	}
}

func TestPostgresTenantMembershipRequiresActiveUser(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	if ok, err := repo.CheckTenantMembership(t.Context(), e.tenant, e.user); err != nil || !ok {
		t.Fatalf("active member: %v/%v", ok, err)
	}
	e.exec(`UPDATE users SET is_active=false WHERE id=$1`, e.user)
	if ok, err := repo.CheckTenantMembership(t.Context(), e.tenant, e.user); err != nil || ok {
		t.Fatalf("disabled user kept workspace access: %v/%v", ok, err)
	}
}
