package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// A team notice has a tenant but no recipient user: it must stay sendable. A customer message whose member was removed is
// still cancelled before SMTP.
func TestPostgresTeamNoticeSurvivesClaimCheckButRemovedMemberIsCancelled(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	team := uuid.NewString()
	e.exec(`INSERT INTO email_outbox (id, tenant_id, recipient_user_id, to_email, template, dedupe_key, next_attempt_at)
	        VALUES ($1, $2, NULL, 'team@example.test', 'media_team_new_order', $3, now() - interval '1 minute')`, team, e.tenant, "k:"+team)
	e.isolate(team)
	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 || claimed[0].ID != team {
		t.Fatalf("claim: %v %v", err, claimed)
	}
	if ok, err := repo.IsClaimValid(ctx, team, claimed[0].Attempts); err != nil || !ok {
		t.Fatalf("team notice must be valid: %v %v", ok, err)
	}
	if ok, err := repo.MarkSent(ctx, team, claimed[0].Attempts, time.Now()); err != nil || !ok || e.row(team).Status != domain.SystemEmailSent {
		t.Fatalf("team notice must end sent: %v %v %q", ok, err, e.row(team).Status)
	}

	cust := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(cust)
	e.exec(`DELETE FROM tenant_members WHERE tenant_id = $1 AND user_id = $2`, e.tenant, e.user)
	claimed, err = repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 || claimed[0].ID != cust {
		t.Fatalf("claim: %v %v", err, claimed)
	}
	if ok, err := repo.IsClaimValid(ctx, cust, claimed[0].Attempts); err != nil || ok || e.row(cust).Status != domain.SystemEmailCancelled {
		t.Fatalf("removed member must be cancelled: %v %v %q", ok, err, e.row(cust).Status)
	}
}
