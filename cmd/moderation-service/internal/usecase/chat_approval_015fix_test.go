package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

// L1: an item soft-deleted after approval must not be published by the relay.
func TestRelayDoesNotPublishDeletedItem(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	f.repo.deleted = map[string]bool{f.itemID: true}
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 0 {
		t.Fatal("deleted item was published")
	}
	events := f.repo.eventsOf(domain.EventApprovedNotDelivered)
	if len(events) != 1 || events[0].Reason != domain.NotDeliveredItemDeleted {
		t.Fatalf("audit events = %+v", events)
	}
	row, _ := f.repo.GetChatApproval(context.Background(), approvalTenant, f.itemID)
	if row.Status != domain.ChatApprovalNotDelivered || row.Reason != domain.NotDeliveredItemDeleted {
		t.Fatalf("row = %+v", row)
	}
}

// L2: replaying the raw event after a manual approval must not publish the
// same event ID from the gate: the relay owns it (eligibility re-check, audit).
func TestGateDuplicateOfManuallyApprovedItemDoesNotPublish(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	res, err := f.gate.Moderate(context.Background(), rawChatEvent("Giá bao nhiêu vậy shop?"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Duplicate || res.Published || len(f.publisher.events) != 0 {
		t.Fatalf("duplicate=%v published=%v events=%d: gate must leave publication to the relay", res.Duplicate, res.Published, len(f.publisher.events))
	}
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 1 {
		t.Fatalf("relay published %d, want 1", len(f.publisher.events))
	}
}

// L3: the relay and the decision refuse at hard expiry minus the safety margin.
func TestExpiryMarginBoundaries(t *testing.T) {
	limit := effectiveHardExpiry(DefaultChatApprovalHardExpiry, 0)
	if limit != 24*time.Hour-5*time.Minute {
		t.Fatalf("default effective = %v", limit)
	}
	if effectiveHardExpiry(time.Hour, -1) != time.Hour || effectiveHardExpiry(75*time.Second, 0) != 75*time.Second ||
		effectiveHardExpiry(time.Hour, 10*time.Minute) != 50*time.Minute {
		t.Fatal("margin disable/clamp/custom wrong")
	}
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{
		{limit - time.Second, ""},
		{limit, ""},
		{limit + time.Second, domain.NotDeliveredHardExpired},
		{-limit - time.Second, domain.NotDeliveredHardExpired},
	} {
		now := time.Now().UTC()
		received := now.Add(-tc.age)
		approval := &domain.ChatApproval{ReceivedAt: &received, Platform: "facebook"}
		if got := chatApprovalIneligible(now, limit, approval, domain.ChatSessionState{Found: true, Status: "live", Platform: "facebook"}); got != tc.want {
			t.Fatalf("age %v: got %q want %q", tc.age, got, tc.want)
		}
	}
}

func TestDecisionAndRelayApplyExpiryMargin(t *testing.T) {
	received, _ := time.Parse(time.RFC3339, commentTime)
	for _, tc := range []struct {
		age       time.Duration
		published int
	}{{24*time.Hour - 6*time.Minute, 1}, {24*time.Hour - 4*time.Minute, 0}} {
		f := newApprovalFixture(t, reviewResult, 10*time.Second)
		f.clock.now = received.Add(tc.age)
		f.uc = NewQueueUsecase(f.repo, staticAccess{}, Options{Clock: f.clock, ChatApprovalHardExpiry: DefaultChatApprovalHardExpiry})
		if err := f.approve(t); err != nil {
			t.Fatal(err)
		}
		relay := NewChatApprovalRelay(f.repo, f.publisher, ChatApprovalRelayOptions{Clock: f.clock, HardExpiry: DefaultChatApprovalHardExpiry})
		if _, err := relay.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(f.publisher.events) != tc.published {
			t.Fatalf("age %v: published %d want %d", tc.age, len(f.publisher.events), tc.published)
		}
		if tc.published == 0 && len(f.repo.eventsOf(domain.EventApprovedNotDelivered)) != 1 {
			t.Fatal("expired approval was not audited")
		}
	}
}
