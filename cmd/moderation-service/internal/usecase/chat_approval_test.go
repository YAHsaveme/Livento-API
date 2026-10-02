package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"github.com/livento/livento/pkg/eventbus"
)

// approvalRepo is an in-memory QueueRepository + ChatApprovalStore with the
// same transactional guarantees as the PostgreSQL implementation: the queue
// decision, the ledger row and the audit event change together or not at all.
type approvalRepo struct {
	*chatGateRepository
	approvals     map[string]*domain.ChatApproval // by item id
	events        []*domain.QueueEvent
	session       domain.ChatSessionState
	failComplete  error
	sessionErr    error
	decideCommits int
	deleted       map[string]bool // item ids soft-deleted after approval
}

func newApprovalRepo() *approvalRepo {
	return &approvalRepo{chatGateRepository: newChatGateRepository(), approvals: map[string]*domain.ChatApproval{}}
}

func (r *approvalRepo) clone(item *domain.ModerationQueueItem) *domain.ModerationQueueItem {
	c := *item
	c.Metadata = cloneMetadata(item.Metadata)
	return &c
}

func (r *approvalRepo) Create(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	if err := r.chatGateRepository.Create(ctx, item, event); err != nil {
		return err
	}
	r.itemsByID[item.ID] = r.clone(item)
	r.events = append(r.events, event)
	return nil
}

func (r *approvalRepo) Get(_ context.Context, tenantID, itemID string, _ bool) (*domain.ModerationQueueItem, error) {
	item, ok := r.itemsByID[itemID]
	if !ok || item.TenantID != tenantID {
		return nil, domain.ErrQueueItemNotFound
	}
	return r.clone(item), nil
}

// The duplicate lookups must see the current (decided) item like PostgreSQL does.
func (r *approvalRepo) GetByIdempotencyKey(ctx context.Context, tenantID, key string) (*domain.ModerationQueueItem, error) {
	item, err := r.chatGateRepository.GetByIdempotencyKey(ctx, tenantID, key)
	if err != nil {
		return nil, err
	}
	return r.Get(ctx, tenantID, item.ID, false)
}

func (r *approvalRepo) GetBySource(ctx context.Context, tenantID string, sourceType domain.QueueSourceType, sourceID string) (*domain.ModerationQueueItem, error) {
	item, err := r.chatGateRepository.GetBySource(ctx, tenantID, sourceType, sourceID)
	if err != nil {
		return nil, err
	}
	return r.Get(ctx, tenantID, item.ID, false)
}

func (r *approvalRepo) Update(_ context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	r.itemsByID[item.ID] = r.clone(item)
	r.events = append(r.events, event)
	return nil
}

func (r *approvalRepo) CreateChatGateItem(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent, approval *domain.ChatApproval) error {
	if err := r.Create(ctx, item, event); err != nil {
		return err
	}
	for _, existing := range r.approvals {
		if existing.TenantID == approval.TenantID && existing.ApprovedEventID == approval.ApprovedEventID {
			return domain.ErrDuplicateItem
		}
	}
	r.approvals[approval.ItemID] = approval
	return nil
}

func (r *approvalRepo) GetChatApproval(_ context.Context, tenantID, itemID string) (*domain.ChatApproval, error) {
	approval, ok := r.approvals[itemID]
	if !ok || approval.TenantID != tenantID {
		return nil, domain.ErrChatApprovalNotFound
	}
	c := *approval
	return &c, nil
}

func (r *approvalRepo) GetChatSessionState(context.Context, string, string) (domain.ChatSessionState, error) {
	return r.session, r.sessionErr
}

func (r *approvalRepo) DecideChatApproval(_ context.Context, item *domain.ModerationQueueItem, expectedFrom domain.QueueStatus, event *domain.QueueEvent, decision domain.ChatApprovalDecision) error {
	if stored := r.itemsByID[item.ID]; stored.Status != expectedFrom {
		return domain.ErrTerminalStatus
	}
	if decision.Approval != nil {
		row := r.approvals[decision.Approval.ItemID]
		if row.Status != domain.ChatApprovalAwaiting {
			return domain.ErrTerminalStatus
		}
		row.Status, row.Reason, row.Payload, row.DecidedAt = decision.Status, decision.Reason, decision.Payload, &decision.DecidedAt
	}
	r.itemsByID[item.ID] = r.clone(item)
	r.events = append(r.events, event)
	if decision.NotDeliveredEvent != nil {
		r.events = append(r.events, decision.NotDeliveredEvent)
	}
	r.decideCommits++
	return nil
}

func (r *approvalRepo) ClaimChatApprovals(_ context.Context, now time.Time, lease time.Duration, limit int) ([]*domain.ChatApproval, error) {
	var claimed []*domain.ChatApproval
	for _, row := range r.approvals {
		if row.Status == domain.ChatApprovalPending && len(claimed) < limit {
			row.Attempts++
			c := *row
			c.ItemDeleted = r.deleted[row.ItemID]
			claimed = append(claimed, &c)
		}
	}
	return claimed, nil
}

func (r *approvalRepo) CompletePublishedChatApproval(_ context.Context, id string, now time.Time) error {
	if r.failComplete != nil {
		return r.failComplete
	}
	for _, row := range r.approvals {
		if row.ID == id && row.Status == domain.ChatApprovalPending {
			row.Status, row.PublishedAt = domain.ChatApprovalPublished, &now
		}
	}
	return nil
}

func (r *approvalRepo) CompleteNotDeliveredChatApproval(_ context.Context, id, reason string, event *domain.QueueEvent, now time.Time) error {
	for _, row := range r.approvals {
		if row.ID == id && row.Status == domain.ChatApprovalPending {
			row.Status, row.Reason = domain.ChatApprovalNotDelivered, reason
			r.events = append(r.events, event)
		}
	}
	return nil
}

func (r *approvalRepo) FailChatApproval(_ context.Context, id, lastError string) error {
	for _, row := range r.approvals {
		if row.ID == id {
			row.LastError = lastError
		}
	}
	return nil
}

func (r *approvalRepo) eventsOf(t domain.QueueEventType) []*domain.QueueEvent {
	var out []*domain.QueueEvent
	for _, e := range r.events {
		if e.EventType == t {
			out = append(out, e)
		}
	}
	return out
}

var reviewResult = ruleengine.Result{
	Version: ruleengine.Version, Action: ruleengine.ActionReview, Status: domain.StatusInReview,
	Severity: domain.SeverityMedium, Priority: 50, RiskScore: 0.5, Passed: false,
}

var allowResult = ruleengine.Result{
	Version: ruleengine.Version, Action: ruleengine.ActionAllow, Severity: domain.SeverityLow, Passed: true,
}

// approvalFixture runs the REAL gate so the ledger row is what production writes.
type approvalFixture struct {
	repo      *approvalRepo
	publisher *recordingChatPublisher
	uc        domain.QueueUsecase
	gate      *ChatModerationGate
	clock     *mutableClock
	itemID    string
}

type mutableClock struct{ now time.Time }

func (c *mutableClock) Now() time.Time { return c.now }

const (
	approvalTenant = "tenant-1"
	approvalAdmin  = "admin-1"
	commentTime    = "2026-08-23T07:00:00Z"
)

type staticAccess struct{}

func (staticAccess) GetRole(context.Context, string, string) (string, error) { return "admin", nil }

func newApprovalFixture(t *testing.T, result ruleengine.Result, decisionDelay time.Duration) *approvalFixture {
	t.Helper()
	commentAt, _ := time.Parse(time.RFC3339, commentTime)
	clock := &mutableClock{now: commentAt.Add(2 * time.Second)}
	repo := newApprovalRepo()
	repo.session = domain.ChatSessionState{Found: true, Status: "live", Platform: domain.PlatformTikTok}
	publisher := &recordingChatPublisher{}
	gate := NewChatModerationGate(repo, publisher, ChatModerationGateOptions{Clock: clock, RuleEngine: fixedRuleEvaluator{result: result}})
	res, err := gate.Moderate(context.Background(), rawChatEvent("Giá bao nhiêu vậy shop?"))
	if err != nil {
		t.Fatal(err)
	}
	clock.now = commentAt.Add(decisionDelay)
	return &approvalFixture{
		repo: repo, publisher: publisher, gate: gate, clock: clock, itemID: res.QueueItem.ID,
		uc: NewQueueUsecase(repo, staticAccess{}, Options{Clock: clock, ChatApprovalHardExpiry: 75 * time.Second}),
	}
}

func (f *approvalFixture) approve(t *testing.T) error {
	t.Helper()
	_, err := f.uc.Decide(context.Background(), approvalTenant, approvalAdmin, f.itemID, domain.DecideQueueItemRequest{Action: domain.DecisionApprove})
	return err
}

func (f *approvalFixture) relay() *ChatApprovalRelay {
	return NewChatApprovalRelay(f.repo, f.publisher, ChatApprovalRelayOptions{Clock: f.clock, HardExpiry: 75 * time.Second})
}

// A review item stores its canonical payload at gate time; nothing is published.
func TestReviewItemStoresCanonicalPayloadAndPublishesNothing(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	row, err := f.repo.GetChatApproval(context.Background(), approvalTenant, f.itemID)
	if err != nil || row.Status != domain.ChatApprovalAwaiting || row.ReceivedAt == nil || row.ReceivedAt.Format(time.RFC3339) != commentTime {
		t.Fatalf("ledger row = %+v err=%v", row, err)
	}
	// Absent moderator: relay never touches awaiting rows; REVIEW items expire without speech.
	if n, err := f.relay().RunOnce(context.Background()); n != 0 || err != nil || len(f.publisher.events) != 0 {
		t.Fatalf("relay handled %d err=%v published=%d", n, err, len(f.publisher.events))
	}
}

// Fresh manual approval: exactly one approved event with approvedEventID and the
// ORIGINAL time/provenance, moderation flipped to approved.
func TestFreshManualApprovalPublishesExactlyOneApprovedEvent(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	item, _ := f.repo.Get(context.Background(), approvalTenant, f.itemID, false)
	want := approvedEventID(item)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 0 {
		t.Fatal("approval must not publish inline; the relay publishes")
	}
	relay := f.relay()
	for i := 0; i < 3; i++ { // repeated relay passes publish once
		if _, err := relay.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.publisher.events) != 1 {
		t.Fatalf("published %d events, want exactly 1", len(f.publisher.events))
	}
	got := f.publisher.events[0]
	if got.topic != domain.TopicChatMessageApproved || got.event.EventID != want || got.event.EventType != domain.TopicChatMessageApproved {
		t.Fatalf("event = %+v want id %s", got, want)
	}
	payload := got.event.Payload.(map[string]any)
	if payload["received_at"] != commentTime || payload["platform_message_id"] != "platform-message-1" || payload["user_id"] != "viewer-1" {
		t.Fatalf("original provenance lost: %v", payload)
	}
	moderation := payload["metadata"].(map[string]any)["moderation"].(map[string]any)
	if moderation["status"] != "approved" || moderation["approved"] != true || moderation["blocked"] != false ||
		moderation["queue_item_id"] != f.itemID || moderation["manual"] != true || moderation["reviewer_id"] != approvalAdmin {
		t.Fatalf("moderation block = %v", moderation)
	}
	row, _ := f.repo.GetChatApproval(context.Background(), approvalTenant, f.itemID)
	if row.Status != domain.ChatApprovalPublished || len(f.repo.eventsOf(domain.EventApprovedNotDelivered)) != 0 {
		t.Fatalf("row=%+v", row)
	}
}

// Expiry is measured from the ORIGINAL comment time, never reset by approval time.
func TestExpiredManualApprovalRecordsAuditedNonDeliveryAndNeverPublishes(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 5*time.Minute)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 0 {
		t.Fatal("hard-expired approval was published")
	}
	events := f.repo.eventsOf(domain.EventApprovedNotDelivered)
	if len(events) != 1 || events[0].Reason != domain.NotDeliveredHardExpired || events[0].Metadata["delivered"] != false || events[0].ActorID != approvalAdmin {
		t.Fatalf("audit events = %+v", events)
	}
	row, _ := f.repo.GetChatApproval(context.Background(), approvalTenant, f.itemID)
	if row.Status != domain.ChatApprovalNotDelivered || row.Reason != domain.NotDeliveredHardExpired || row.ReceivedAt.Format(time.RFC3339) != commentTime {
		t.Fatalf("row=%+v (timestamp must not be reset)", row)
	}
	item, _ := f.repo.Get(context.Background(), approvalTenant, f.itemID, false)
	if item.Status != domain.StatusApproved {
		t.Fatalf("item status %s: queue still records the human decision", item.Status)
	}
}

func TestManualApprovalIneligibleSessionReasons(t *testing.T) {
	for name, tc := range map[string]struct {
		session domain.ChatSessionState
		want    string
	}{
		"session not live": {domain.ChatSessionState{Found: true, Status: "ended", Platform: domain.PlatformTikTok}, domain.NotDeliveredSessionNotLive},
		"session missing":  {domain.ChatSessionState{}, domain.NotDeliveredSessionNotLive},
		"binding inactive": {domain.ChatSessionState{Found: true, Status: "live", Platform: domain.PlatformTikTok, ExternalSessionID: "another-live"}, domain.NotDeliveredBindingInactive},
	} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalFixture(t, reviewResult, 10*time.Second)
			f.repo.session = tc.session
			if err := f.approve(t); err != nil {
				t.Fatal(err)
			}
			events := f.repo.eventsOf(domain.EventApprovedNotDelivered)
			if len(events) != 1 || events[0].Reason != tc.want || events[0].Metadata["stage"] != "decision" {
				t.Fatalf("events = %+v want %s", events, tc.want)
			}
			if _, err := f.relay().RunOnce(context.Background()); err != nil || len(f.publisher.events) != 0 {
				t.Fatalf("relay err=%v published=%d", err, len(f.publisher.events))
			}
		})
	}
}

// Eligibility is checked again at relay time.
func TestRelayRechecksEligibilityAtPublishTime(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	f.clock.now = f.clock.now.Add(2 * time.Minute) // approval committed, relay is late
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := f.repo.eventsOf(domain.EventApprovedNotDelivered)
	if len(f.publisher.events) != 0 || len(events) != 1 || events[0].Reason != domain.NotDeliveredHardExpired || events[0].Metadata["stage"] != "relay" {
		t.Fatalf("published=%d events=%+v", len(f.publisher.events), events)
	}
	// And a session that ended after the decision.
	g := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := g.approve(t); err != nil {
		t.Fatal(err)
	}
	g.repo.session.Status = "ended"
	if _, err := g.relay().RunOnce(context.Background()); err != nil || len(g.publisher.events) != 0 ||
		g.repo.eventsOf(domain.EventApprovedNotDelivered)[0].Reason != domain.NotDeliveredSessionNotLive {
		t.Fatalf("published=%d err=%v", len(g.publisher.events), err)
	}
}

// Crash after the decision commit, before publish: the relay publishes once after restart.
func TestCrashAfterDecisionBeforePublishPublishesOnceAfterRestart(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	f.publisher.err = errors.New("broker down")
	if _, err := f.relay().RunOnce(context.Background()); err == nil {
		t.Fatal("want publish failure surfaced")
	}
	row, _ := f.repo.GetChatApproval(context.Background(), approvalTenant, f.itemID)
	if row.Status != domain.ChatApprovalPending || row.LastError == "" {
		t.Fatalf("row must stay pending with its error: %+v", row)
	}
	f.publisher.err = nil
	restarted := f.relay() // a new process
	if _, err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 1 {
		t.Fatalf("published %d, want 1", len(f.publisher.events))
	}
}

// Crash between publish and the published mark: the identity is identical on re-publish
// (013 deduplicates on it); nothing else changes.
func TestRepublishAfterLostPublishedMarkKeepsEventIdentity(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	f.repo.failComplete = errors.New("db blip")
	_, _ = f.relay().RunOnce(context.Background())
	f.repo.failComplete = nil
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.publisher.events) != 2 || f.publisher.events[0].event.EventID != f.publisher.events[1].event.EventID {
		t.Fatalf("events = %+v", f.publisher.events)
	}
}

// Double click: one decision, one event identity, no second ledger transition.
func TestDuplicateManualApprovalIsTerminalAndPublishesOnce(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	if err := f.approve(t); !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("second approve = %v, want terminal", err)
	}
	if _, err := f.relay().RunOnce(context.Background()); err != nil || len(f.publisher.events) != 1 || f.repo.decideCommits != 1 {
		t.Fatalf("published=%d commits=%d err=%v", len(f.publisher.events), f.repo.decideCommits, err)
	}
}

// A concurrent decision that lost the race is refused by the guarded write.
func TestConcurrentApprovalLosesGuardedWrite(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	stale, _ := f.repo.Get(context.Background(), approvalTenant, f.itemID, false)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	// Second approver still holds the pre-decision item (status in_review).
	err := f.repo.DecideChatApproval(context.Background(), stale, domain.StatusInReview, &domain.QueueEvent{}, domain.ChatApprovalDecision{})
	if !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("stale decide = %v", err)
	}
}

// A message the gate auto-approved cannot be approved again manually, and an
// identical message that goes the manual route has the same event identity.
func TestAutoApprovedMessageCannotDoublePublish(t *testing.T) {
	auto := newApprovalFixture(t, allowResult, 10*time.Second)
	if len(auto.publisher.events) != 1 {
		t.Fatalf("auto path published %d", len(auto.publisher.events))
	}
	autoID := auto.publisher.events[0].event.EventID
	if err := auto.approve(t); !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("manual approve of auto-approved = %v", err)
	}
	if n, _ := auto.relay().RunOnce(context.Background()); n != 0 || len(auto.publisher.events) != 1 {
		t.Fatalf("relay handled %d, events %d", n, len(auto.publisher.events))
	}
	if _, err := auto.repo.GetChatApproval(context.Background(), approvalTenant, auto.itemID); !errors.Is(err, domain.ErrChatApprovalNotFound) {
		t.Fatal("auto-approved items must not get a ledger row")
	}
	manual := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := manual.approve(t); err != nil {
		t.Fatal(err)
	}
	if _, err := manual.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if manual.publisher.events[0].event.EventID != autoID {
		t.Fatalf("auto and manual approval of the same message must share identity: %s vs %s", autoID, manual.publisher.events[0].event.EventID)
	}
}

// An item the chat gate did not create (a reviewer-created queue item, or one
// that predates the ledger) can never publish: audited no_canonical_message.
func TestApprovalWithoutLedgerRowRecordsNoCanonicalMessage(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	delete(f.repo.approvals, f.itemID)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	events := f.repo.eventsOf(domain.EventApprovedNotDelivered)
	if len(events) != 1 || events[0].Reason != domain.NotDeliveredNoCanonicalMessage {
		t.Fatalf("events = %+v", events)
	}
	if n, _ := f.relay().RunOnce(context.Background()); n != 0 || len(f.publisher.events) != 0 {
		t.Fatal("nothing may be published")
	}
}

func TestApprovalWithoutDurableStoreFailsClosed(t *testing.T) {
	repo := newChatGateRepository() // QueueRepository only
	repo.itemsByID["i1"] = &domain.ModerationQueueItem{ID: "i1", TenantID: approvalTenant, Platform: domain.PlatformTikTok,
		SourceType: domain.SourceTypeChatMessage, SubjectType: domain.SubjectTypeComment, ContentText: "x", ContentHash: "h",
		Severity: domain.SeverityLow, Status: domain.StatusInReview}
	uc := NewQueueUsecase(repo, staticAccess{}, Options{})
	_, err := uc.Decide(context.Background(), approvalTenant, approvalAdmin, "i1", domain.DecideQueueItemRequest{Action: domain.DecisionApprove})
	if !errors.Is(err, domain.ErrChatApprovalUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionLookupFailureLeavesItemUndecided(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	f.repo.sessionErr = errors.New("db down")
	if err := f.approve(t); err == nil {
		t.Fatal("approve must fail while eligibility cannot be established")
	}
	item, _ := f.repo.Get(context.Background(), approvalTenant, f.itemID, false)
	if item.Status != domain.StatusInReview || f.repo.decideCommits != 0 {
		t.Fatalf("item must stay reviewable: %s", item.Status)
	}
}

// Tenant isolation: another tenant cannot decide, see or publish the item.
func TestCrossTenantApprovalIsNotFound(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	_, err := f.uc.Decide(context.Background(), "tenant-2", approvalAdmin, f.itemID, domain.DecideQueueItemRequest{Action: domain.DecisionApprove})
	if !errors.Is(err, domain.ErrQueueItemNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// E1: PATCH status -> approved on a chat item is rejected, Decide is the only path.
func TestPatchStatusApprovedOnChatItemIsRejected(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	approved := domain.StatusApproved
	_, err := f.uc.Update(context.Background(), approvalTenant, approvalAdmin, f.itemID, domain.UpdateQueueItemRequest{Status: &approved})
	if !errors.Is(err, domain.ErrChatApprovalRequiresDecision) {
		t.Fatalf("err = %v", err)
	}
	item, _ := f.repo.Get(context.Background(), approvalTenant, f.itemID, false)
	if item.Status != domain.StatusInReview || len(f.repo.eventsOf(domain.EventUpdated)) != 0 {
		t.Fatal("rejected PATCH must not change anything")
	}
	// Other fields keep working, and so does the sibling escalation.
	priority := 90
	if _, err := f.uc.Update(context.Background(), approvalTenant, approvalAdmin, f.itemID, domain.UpdateQueueItemRequest{Priority: &priority}); err != nil {
		t.Fatalf("other PATCH fields must be unchanged: %v", err)
	}
	// A non-chat item may still be approved through PATCH.
	f.repo.itemsByID["ai-1"] = &domain.ModerationQueueItem{ID: "ai-1", TenantID: approvalTenant, Platform: domain.PlatformTikTok,
		SourceType: domain.SourceTypeAIOutput, SubjectType: domain.SubjectTypeScript, ContentText: "x", ContentHash: "h",
		Severity: domain.SeverityLow, Status: domain.StatusInReview}
	if _, err := f.uc.Update(context.Background(), approvalTenant, approvalAdmin, "ai-1", domain.UpdateQueueItemRequest{Status: &approved}); err != nil {
		t.Fatalf("non-chat PATCH approval changed: %v", err)
	}
}

// The event the relay publishes is consumable as a P0 approved event: the
// provenance fields the AI connector requires are present.
func TestPublishedEventCarriesProvenanceTheConsumerRequires(t *testing.T) {
	f := newApprovalFixture(t, reviewResult, 10*time.Second)
	if err := f.approve(t); err != nil {
		t.Fatal(err)
	}
	if _, err := f.relay().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ev eventbus.Event = f.publisher.events[0].event
	payload := ev.Payload.(map[string]any)
	for _, key := range []string{"tenant_id", "session_id", "message", "received_at", "platform_message_id", "user_id", "idempotency_key"} {
		if payload[key] == nil || payload[key] == "" {
			t.Fatalf("payload missing %s: %v", key, payload)
		}
	}
	if ev.TenantID != approvalTenant || ev.SessionID != "session-1" || ev.CorrelationID != "corr-1" {
		t.Fatalf("envelope = %+v", ev)
	}
}

// Pins the alignment with the Runtime: backend_service platform_events/models.py
// MAX_STALENESS_SEC = 24h, rejected as occurred_at_out_of_range (Runtime 7c39c23).
// An approval the Runtime would reject must be recorded hard_expired, not published.
func TestDefaultHardExpiryMatchesRuntimeIngestionRule(t *testing.T) {
	const runtimeMaxStalenessSec = 24 * 60 * 60
	if DefaultChatApprovalHardExpiry != runtimeMaxStalenessSec*time.Second {
		t.Fatalf("default %v != Runtime MAX_STALENESS_SEC %ds", DefaultChatApprovalHardExpiry, runtimeMaxStalenessSec)
	}
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{
		{23 * time.Hour, ""},
		{DefaultChatApprovalHardExpiry, ""},
		{DefaultChatApprovalHardExpiry + time.Second, domain.NotDeliveredHardExpired},
		{-DefaultChatApprovalHardExpiry - time.Second, domain.NotDeliveredHardExpired},
	} {
		now := time.Now().UTC()
		received := now.Add(-tc.age)
		approval := &domain.ChatApproval{ReceivedAt: &received, Platform: "facebook"}
		session := domain.ChatSessionState{Found: true, Status: "live", Platform: "facebook"}
		if got := chatApprovalIneligible(now, DefaultChatApprovalHardExpiry, approval, session); got != tc.want {
			t.Fatalf("age %v: got %q want %q", tc.age, got, tc.want)
		}
	}
	// A paused stream is not live.
	now := time.Now().UTC()
	approval := &domain.ChatApproval{ReceivedAt: &now, Platform: "facebook"}
	if got := chatApprovalIneligible(now, time.Hour, approval, domain.ChatSessionState{Found: true, Status: "paused", Platform: "facebook"}); got != domain.NotDeliveredSessionNotLive {
		t.Fatalf("paused = %q", got)
	}
	// Default option is applied by the usecase and relay.
	if NewQueueUsecase(newApprovalRepo(), staticAccess{}, Options{}).(*queueUsecase).hardExpiry != DefaultChatApprovalHardExpiry {
		t.Fatal("usecase default not applied")
	}
}
