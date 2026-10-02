package repository

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

// L1: soft-deleting an item with a pending ledger row resolves the row in the
// same transaction; the claim also flags a deleted item for the relay.
func TestPostgresSoftDeleteResolvesPendingApprovalAndClaimFlagsDeletedItem(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	mk := func() seeded {
		s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
		if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
			t.Fatal(err)
		}
		if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := mk()
	now := time.Now().UTC().Truncate(time.Microsecond)
	del := &domain.QueueEvent{ID: uuid.NewString(), TenantID: tenantID, ItemID: s.itemID, EventType: domain.EventDeleted, ActorID: "admin", OccurredAt: now, Metadata: map[string]any{}}
	if err := d.repo.SoftDelete(t.Context(), tenantID, s.itemID, "admin", now, del); err != nil {
		t.Fatal(err)
	}
	row, err := d.repo.GetChatApproval(t.Context(), tenantID, s.itemID)
	if err != nil || row.Status != domain.ChatApprovalNotDelivered || row.Reason != domain.NotDeliveredItemDeleted {
		t.Fatalf("row=%+v err=%v", row, err)
	}
	if n := d.count(t, `SELECT count(*) FROM moderation_queue_events WHERE item_id=$1 AND event_type='approved_not_delivered' AND reason=$2`, s.itemID, domain.NotDeliveredItemDeleted); n != 1 {
		t.Fatalf("audit events = %d", n)
	}
	if rows, _ := d.repo.ClaimChatApprovals(t.Context(), now, time.Minute, 10); len(rows) != 0 {
		t.Fatalf("resolved row was claimed: %d", len(rows))
	}

	// Deleted by another path (row still pending): the claim reports it.
	s2 := mk()
	if _, err := d.db.Exec(t.Context(), `UPDATE moderation_queue_items SET deleted_at = now() WHERE id = $1`, s2.itemID); err != nil {
		t.Fatal(err)
	}
	rows, err := d.repo.ClaimChatApprovals(t.Context(), now, time.Minute, 10)
	if err != nil || len(rows) != 1 || !rows[0].ItemDeleted {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
}
