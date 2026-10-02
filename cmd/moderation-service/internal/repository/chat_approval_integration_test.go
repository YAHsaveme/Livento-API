package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

type approvalDB struct {
	repo *PostgresQueueRepository
	db   *pgxpool.Pool
}

func migration(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// This suite needs an explicitly named disposable loopback database
// (LIVENTO_MODERATION_TEST_DATABASE_URL, database livento_moderation_test).
// Each test gets a fresh schema and the real moderation migrations
// 000013 and 000048; it never targets a shared or remote database.
func approvalDBForTest(t *testing.T) approvalDB {
	t.Helper()
	raw := os.Getenv("LIVENTO_MODERATION_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_MODERATION_TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_moderation_test" {
		t.Fatal("moderation integration tests require a loopback livento_moderation_test database")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "moderation_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanupCtx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		CREATE TABLE tenants (id UUID PRIMARY KEY);
		CREATE TABLE stream_sessions (
			id UUID PRIMARY KEY,
			tenant_id UUID NOT NULL REFERENCES tenants(id),
			platform TEXT NOT NULL,
			platform_account_id TEXT,
			external_session_id TEXT,
			status TEXT NOT NULL
		);
		CREATE FUNCTION set_updated_at() RETURNS TRIGGER LANGUAGE plpgsql AS $$
		BEGIN NEW.updated_at = CURRENT_TIMESTAMP; RETURN NEW; END $$;`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"000013_moderation_queue.up.sql", "000048_moderation_chat_approval_ledger.up.sql"} {
		if _, err := pool.Exec(ctx, migration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return approvalDB{repo: NewPostgresQueueRepository(pool), db: pool}
}

type seeded struct {
	tenantID, sessionID, itemID string
	item                        *domain.ModerationQueueItem
	approval                    *domain.ChatApproval
	event                       *domain.QueueEvent
}

func (d approvalDB) seedTenantSession(t *testing.T, status string) (tenantID, sessionID string) {
	t.Helper()
	tenantID, sessionID = uuid.NewString(), uuid.NewString()
	if _, err := d.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES($1)", tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), `
		INSERT INTO stream_sessions(id, tenant_id, platform, platform_account_id, external_session_id, status)
		VALUES($1,$2,'facebook','page-1','live-1',$3)`, sessionID, tenantID, status); err != nil {
		t.Fatal(err)
	}
	return
}

func newSeed(tenantID, sessionID string, receivedAt time.Time) seeded {
	now := time.Now().UTC().Truncate(time.Microsecond)
	itemID := uuid.NewString()
	item := &domain.ModerationQueueItem{
		ID: itemID, TenantID: tenantID, SessionID: sessionID, Platform: domain.PlatformFacebook,
		SourceType: domain.SourceTypeChatMessage, SourceID: "src-" + itemID, IdempotencyKey: "idem-" + itemID,
		SubjectType: domain.SubjectTypeComment, ContentText: "hello", ContentHash: strings.Repeat("a", 64),
		Severity: domain.SeverityMedium, Priority: 50, Status: domain.StatusInReview,
		Metadata: map[string]any{}, DecisionMetadata: map[string]any{}, CreatedBy: "system:moderation_chat_gate",
		CreatedAt: now, UpdatedAt: now,
	}
	approval := &domain.ChatApproval{
		ID: uuid.NewString(), TenantID: tenantID, ItemID: itemID, SessionID: sessionID,
		ApprovedEventID: uuid.NewString(), CorrelationID: "corr", Platform: domain.PlatformFacebook,
		PlatformAccountID: "page-1", ExternalSessionID: "live-1", ReceivedAt: &receivedAt,
		Payload: map[string]any{"message": "hello", "metadata": map[string]any{"moderation": map[string]any{"status": "in_review"}}},
		Status:  domain.ChatApprovalAwaiting, CreatedAt: now,
	}
	event := &domain.QueueEvent{ID: uuid.NewString(), TenantID: tenantID, ItemID: itemID, EventType: domain.EventCreated, ToStatus: domain.StatusInReview, ActorID: "system:moderation_chat_gate", OccurredAt: now, Metadata: map[string]any{}}
	return seeded{tenantID: tenantID, sessionID: sessionID, itemID: itemID, item: item, approval: approval, event: event}
}

func (d approvalDB) decide(t *testing.T, s seeded, from domain.QueueStatus, status domain.ChatApprovalStatus, reason string, notDelivered bool) error {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	approved := *s.item
	approved.Status = domain.StatusApproved
	approved.UpdatedAt = now
	decisionEvent := &domain.QueueEvent{ID: uuid.NewString(), TenantID: s.tenantID, ItemID: s.itemID, EventType: domain.EventDecision, FromStatus: from, ToStatus: domain.StatusApproved, ActorID: "admin", OccurredAt: now, Metadata: map[string]any{}}
	decision := domain.ChatApprovalDecision{Approval: s.approval, Status: status, Reason: reason, DecidedAt: now,
		Payload: map[string]any{"message": "hello", "metadata": map[string]any{"moderation": map[string]any{"status": "approved"}}}}
	if notDelivered {
		decision.NotDeliveredEvent = &domain.QueueEvent{ID: uuid.NewString(), TenantID: s.tenantID, ItemID: s.itemID, EventType: domain.EventApprovedNotDelivered, FromStatus: domain.StatusApproved, ToStatus: domain.StatusApproved, ActorID: "admin", Reason: reason, OccurredAt: now, Metadata: map[string]any{"reason": reason}}
	}
	return d.repo.DecideChatApproval(t.Context(), &approved, from, decisionEvent, decision)
}

func (d approvalDB) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.db.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgresGateItemAndLedgerAreAtomicAndDeduplicated(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	got, err := d.repo.GetChatApproval(t.Context(), tenantID, s.itemID)
	if err != nil || got.Status != domain.ChatApprovalAwaiting || got.ApprovedEventID != s.approval.ApprovedEventID || got.ReceivedAt == nil || !got.ReceivedAt.Equal(*s.approval.ReceivedAt) {
		t.Fatalf("ledger = %+v err=%v", got, err)
	}
	// Tenant isolation at the repository.
	if _, err := d.repo.GetChatApproval(t.Context(), uuid.NewString(), s.itemID); !errors.Is(err, domain.ErrChatApprovalNotFound) {
		t.Fatalf("cross-tenant read = %v", err)
	}
	// A duplicate item rolls the whole transaction back: no second ledger row.
	dup := newSeed(tenantID, sessionID, time.Now().UTC())
	dup.item.IdempotencyKey, dup.item.SourceID = s.item.IdempotencyKey, s.item.SourceID
	if err := d.repo.CreateChatGateItem(t.Context(), dup.item, dup.event, dup.approval); !errors.Is(err, domain.ErrDuplicateItem) {
		t.Fatalf("duplicate = %v", err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_chat_approvals"); n != 1 {
		t.Fatalf("ledger rows = %d", n)
	}
	// A duplicate ledger identity (same approved event id) also rolls the item back.
	clash := newSeed(tenantID, sessionID, time.Now().UTC())
	clash.approval.ApprovedEventID = s.approval.ApprovedEventID
	if err := d.repo.CreateChatGateItem(t.Context(), clash.item, clash.event, clash.approval); !errors.Is(err, domain.ErrDuplicateItem) {
		t.Fatalf("clash = %v", err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_queue_items WHERE id = $1", clash.itemID); n != 0 {
		t.Fatal("item survived a failed ledger insert")
	}
}

func TestPostgresDecideCommitsDecisionLedgerAndAuditTogether(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); err != nil {
		t.Fatal(err)
	}
	item, _ := d.repo.Get(t.Context(), tenantID, s.itemID, false)
	row, _ := d.repo.GetChatApproval(t.Context(), tenantID, s.itemID)
	if item.Status != domain.StatusApproved || row.Status != domain.ChatApprovalPending || row.DecidedAt == nil {
		t.Fatalf("item=%s row=%+v", item.Status, row)
	}
	if got := row.Payload["metadata"].(map[string]any)["moderation"].(map[string]any)["status"]; got != "approved" {
		t.Fatalf("stored approved payload = %v", row.Payload)
	}
	// Double click / stale second approver: refused and nothing changes.
	if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("second decide = %v", err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_queue_events WHERE item_id=$1 AND event_type='decision'", s.itemID); n != 1 {
		t.Fatalf("decision events = %d, want 1", n)
	}
	// The queue write itself is guarded by the expected status (an item without a
	// ledger row has no second guard): a stale approver cannot overwrite a decision.
	noLedger := s
	noLedger.approval = nil
	if err := d.decide(t, noLedger, domain.StatusInReview, domain.ChatApprovalNotDelivered, domain.NotDeliveredNoCanonicalMessage, true); !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("stale ledgerless decide = %v", err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_queue_events WHERE item_id=$1 AND event_type='approved_not_delivered'", s.itemID); n != 0 {
		t.Fatalf("a refused decision must not write audit events, got %d", n)
	}
}

func TestPostgresDecideRollsBackWhenLedgerRowAlreadyDecided(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), "UPDATE moderation_chat_approvals SET status='published' WHERE item_id=$1", s.itemID); err != nil {
		t.Fatal(err)
	}
	if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); !errors.Is(err, domain.ErrTerminalStatus) {
		t.Fatalf("decide = %v", err)
	}
	item, _ := d.repo.Get(t.Context(), tenantID, s.itemID, false)
	if item.Status != domain.StatusInReview || d.count(t, "SELECT count(*) FROM moderation_queue_events WHERE item_id=$1 AND event_type='decision'", s.itemID) != 0 {
		t.Fatal("a failed ledger transition must roll the queue decision back")
	}
}

func TestPostgresNotDeliveredIsAuditedWithNewEventType(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalNotDelivered, domain.NotDeliveredHardExpired, true); err != nil {
		t.Fatal(err)
	}
	row, _ := d.repo.GetChatApproval(t.Context(), tenantID, s.itemID)
	if row.Status != domain.ChatApprovalNotDelivered || row.Reason != domain.NotDeliveredHardExpired {
		t.Fatalf("row = %+v", row)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_queue_events WHERE item_id=$1 AND event_type='approved_not_delivered' AND reason='hard_expired'", s.itemID); n != 1 {
		t.Fatalf("approved_not_delivered events = %d", n)
	}
	// Not-delivered rows are never claimed by the relay.
	claimed, err := d.repo.ClaimChatApprovals(t.Context(), time.Now().UTC(), time.Minute, 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("claimed %d err=%v", len(claimed), err)
	}
	// The DB itself refuses a not_delivered row without a reason.
	if _, err := d.db.Exec(t.Context(), "UPDATE moderation_chat_approvals SET reason=NULL WHERE item_id=$1", s.itemID); err == nil {
		t.Fatal("reason check constraint not enforced")
	}
}

func TestPostgresRelayClaimLeaseAndCompletion(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	var seeds []seeded
	for i := 0; i < 4; i++ {
		s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
		if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
			t.Fatal(err)
		}
		if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, s)
	}
	// Concurrent relays never claim the same row.
	now := time.Now().UTC()
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimedIDs := map[string]int{}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := d.repo.ClaimChatApprovals(t.Context(), now, time.Minute, 2)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			for _, r := range rows {
				claimedIDs[r.ID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(claimedIDs) != 4 {
		t.Fatalf("claimed %d distinct rows, want 4", len(claimedIDs))
	}
	for id, n := range claimedIDs {
		if n != 1 {
			t.Fatalf("row %s claimed %d times", id, n)
		}
	}
	// A live lease blocks re-claim; an expired lease (crashed relay) allows it.
	if rows, _ := d.repo.ClaimChatApprovals(t.Context(), now.Add(time.Second), time.Minute, 10); len(rows) != 0 {
		t.Fatalf("re-claimed %d rows under a live lease", len(rows))
	}
	rows, err := d.repo.ClaimChatApprovals(t.Context(), now.Add(2*time.Minute), time.Minute, 10)
	if err != nil || len(rows) != 4 {
		t.Fatalf("expired lease reclaim = %d err=%v", len(rows), err)
	}
	if rows[0].Attempts != 2 {
		t.Fatalf("attempts = %d", rows[0].Attempts)
	}
	// Complete one as published, one as not delivered (audited), one failed.
	if err := d.repo.CompletePublishedChatApproval(t.Context(), rows[0].ID, now); err != nil {
		t.Fatal(err)
	}
	event := &domain.QueueEvent{ID: uuid.NewString(), TenantID: tenantID, ItemID: rows[1].ItemID, EventType: domain.EventApprovedNotDelivered, FromStatus: domain.StatusApproved, ToStatus: domain.StatusApproved, Reason: domain.NotDeliveredSessionNotLive, OccurredAt: now, Metadata: map[string]any{"stage": "relay"}}
	if err := d.repo.CompleteNotDeliveredChatApproval(t.Context(), rows[1].ID, domain.NotDeliveredSessionNotLive, event, now); err != nil {
		t.Fatal(err)
	}
	// Completing twice (concurrent relay) is a no-op, never a second audit event.
	if err := d.repo.CompleteNotDeliveredChatApproval(t.Context(), rows[1].ID, domain.NotDeliveredSessionNotLive, &domain.QueueEvent{ID: uuid.NewString(), TenantID: tenantID, ItemID: rows[1].ItemID, EventType: domain.EventApprovedNotDelivered, OccurredAt: now, Metadata: map[string]any{}}, now); err != nil {
		t.Fatal(err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_queue_events WHERE event_type='approved_not_delivered'"); n != 1 {
		t.Fatalf("audit events = %d", n)
	}
	if err := d.repo.FailChatApproval(t.Context(), rows[2].ID, "broker down"); err != nil {
		t.Fatal(err)
	}
	if n := d.count(t, "SELECT count(*) FROM moderation_chat_approvals WHERE status='pending'"); n != 2 {
		t.Fatalf("pending = %d, want 2", n)
	}
	_ = seeds
}

func TestPostgresCountPendingChatApprovals(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	if n, err := d.repo.CountPendingChatApprovals(t.Context()); err != nil || n != 0 {
		t.Fatalf("awaiting counted as pending: %d %v", n, err)
	}
	if err := d.decide(t, s, domain.StatusInReview, domain.ChatApprovalPending, "", false); err != nil {
		t.Fatal(err)
	}
	if n, err := d.repo.CountPendingChatApprovals(t.Context()); err != nil || n != 1 {
		t.Fatalf("pending = %d %v", n, err)
	}
}

func TestPostgresSessionStateForEligibility(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	state, err := d.repo.GetChatSessionState(t.Context(), tenantID, sessionID)
	if err != nil || !state.Found || state.Status != "live" || state.PlatformAccountID != "page-1" || state.ExternalSessionID != "live-1" || state.Platform != "facebook" {
		t.Fatalf("state = %+v err=%v", state, err)
	}
	if other, err := d.repo.GetChatSessionState(t.Context(), uuid.NewString(), sessionID); err != nil || other.Found {
		t.Fatalf("cross-tenant state = %+v err=%v", other, err)
	}
}

func TestMigration000048DownRefusesToDropAuditRowsThenUpDownUp(t *testing.T) {
	d := approvalDBForTest(t)
	tenantID, sessionID := d.seedTenantSession(t, "live")
	s := newSeed(tenantID, sessionID, time.Now().UTC().Truncate(time.Microsecond))
	if err := d.repo.CreateChatGateItem(t.Context(), s.item, s.event, s.approval); err != nil {
		t.Fatal(err)
	}
	down := migration(t, "000048_moderation_chat_approval_ledger.down.sql")
	if _, err := d.db.Exec(t.Context(), down); err == nil || !strings.Contains(err.Error(), "refusing to drop") {
		t.Fatalf("down with audit rows = %v, want refusal", err)
	}
	if d.count(t, "SELECT count(*) FROM moderation_chat_approvals") != 1 {
		t.Fatal("the refused down must keep the audit rows")
	}
	// A deliberate, operator-run archive-and-delete unblocks the rollback.
	if _, err := d.db.Exec(t.Context(), "DELETE FROM moderation_chat_approvals"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), down); err != nil {
		t.Fatalf("down on empty ledger: %v", err)
	}
	if _, err := d.db.Exec(t.Context(), `INSERT INTO moderation_queue_events (tenant_id, item_id, event_type) VALUES ($1,$2,'approved_not_delivered')`, tenantID, s.itemID); err == nil {
		t.Fatal("down must restore the narrower event type constraint")
	}
	if _, err := d.db.Exec(t.Context(), migration(t, "000048_moderation_chat_approval_ledger.up.sql")); err != nil {
		t.Fatalf("up after down: %v", err)
	}
	// With an approved_not_delivered event present the down refuses as well.
	if _, err := d.db.Exec(t.Context(), `INSERT INTO moderation_queue_events (tenant_id, item_id, event_type, reason) VALUES ($1,$2,'approved_not_delivered','hard_expired')`, tenantID, s.itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), down); err == nil || !strings.Contains(err.Error(), "refusing to drop") {
		t.Fatalf("down with audit events = %v, want refusal", err)
	}
}
