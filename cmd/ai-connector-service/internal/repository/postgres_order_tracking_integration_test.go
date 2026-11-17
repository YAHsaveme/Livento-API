package repository

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// "Chốt qua comment" (000097) against a real, disposable PostgreSQL with the full migration chain
// (scripts/test-order-tracking-postgres.sh):
//
//	LIVENTO_ORDER_TEST_DATABASE_URL      superuser, used ONLY to seed, inspect and sweep (the owner's view)
//	LIVENTO_ORDER_TEST_APP_DATABASE_URL  NOSUPERUSER NOBYPASSRLS, NOT the owner, granted per the runbook
//
// The repository under test always runs as the restricted app role, so every statement must work under RLS.
func orderPool(t *testing.T, key string) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the order tracking suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_order_") {
		t.Fatalf("%s must point at a loopback livento_order_* database", key)
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 16
	db, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func orderSetup(t *testing.T) (*pgxpool.Pool, domain.OrderTrackingRepository) {
	t.Helper()
	admin := orderPool(t, "LIVENTO_ORDER_TEST_DATABASE_URL")
	app := orderPool(t, "LIVENTO_ORDER_TEST_APP_DATABASE_URL")
	requireUnprivileged(t, app)
	var owner bool
	if err := app.QueryRow(context.Background(), `SELECT pg_get_userbyid(relowner) = current_user FROM pg_class WHERE oid = 'public.order_intent_results'::regclass`).Scan(&owner); err != nil || owner {
		t.Fatalf("the app role must not own the tables (owner=%v err=%v): RLS would be bypassed", owner, err)
	}
	return admin, NewPostgresOrderTrackingRepository(app)
}

type orderFixture struct {
	tenant, session string
	spA, spB        string // session product ids
	prodA, prodB    string
}

func orderExec(t *testing.T, admin *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// seedOrderSession creates a tenant (or reuses one) with a session holding two products.
func seedOrderSession(t *testing.T, admin *pgxpool.Pool, tenant string) orderFixture {
	t.Helper()
	f := orderFixture{tenant: tenant, session: uuid.NewString(), spA: uuid.NewString(), spB: uuid.NewString(), prodA: uuid.NewString(), prodB: uuid.NewString()}
	host, config := uuid.NewString(), uuid.NewString()
	if f.tenant == "" {
		f.tenant = uuid.NewString()
		owner := uuid.NewString()
		orderExec(t, admin, `INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@order.test")
		orderExec(t, admin, `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, f.tenant, "t-"+f.tenant, owner)
	}
	orderExec(t, admin, `INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, f.tenant)
	orderExec(t, admin, `INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, f.tenant)
	orderExec(t, admin, `INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at)
		VALUES ($1, $2, $3, $4, 'order', 'account-1', 'draft', now(), now() + interval '2 hours')`, f.session, f.tenant, host, config)
	for i, p := range [][2]string{{f.prodA, f.spA}, {f.prodB, f.spB}} {
		orderExec(t, admin, `INSERT INTO product_catalog_items (id, tenant_id, name) VALUES ($1, $2, $3)`, p[0], f.tenant, fmt.Sprintf("Sản phẩm %d", i+1))
		orderExec(t, admin, `INSERT INTO stream_session_products (id, tenant_id, session_id, product_id, display_order) VALUES ($1, $2, $3, $4, $5)`, p[1], f.tenant, f.session, p[0], i)
	}
	return f
}

func setOrderSessionStatus(t *testing.T, admin *pgxpool.Pool, f orderFixture, status string, endedAgo time.Duration) {
	t.Helper()
	if endedAgo > 0 {
		orderExec(t, admin, `UPDATE stream_sessions SET status = $2, actual_start_at = now() - $3::interval - interval '1 hour', actual_end_at = now() - $3::interval WHERE id = $1`,
			f.session, status, fmt.Sprintf("%d seconds", int(endedAgo.Seconds())))
		return
	}
	orderExec(t, admin, `UPDATE stream_sessions SET status = $2 WHERE id = $1`, f.session, status)
}

func enableOrders(t *testing.T, repo domain.OrderTrackingRepository, f orderFixture) map[string]string {
	t.Helper()
	view, err := repo.PutOrderSettings(context.Background(), f.tenant, f.session, domain.OrderSettingsInput{Enabled: true, Codes: []domain.OrderCodeInput{
		{SessionProductID: f.spA, Code: "A01"}, {ProductID: f.prodB, Code: "B02"},
	}}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	cfg, err := repo.LoadOrderIngestConfig(context.Background(), f.tenant, f.session)
	if err != nil || !cfg.Enabled || len(cfg.Codes) != 2 || !view.Enabled {
		t.Fatalf("config after enable: %+v %v", cfg, err)
	}
	ids := map[string]string{}
	for _, c := range cfg.Codes {
		ids[c.Code] = c.ID
	}
	return ids
}

func orderRecord(f orderFixture, codeID, source, author string, qty int) domain.OrderIntentRecord {
	return domain.OrderIntentRecord{
		TenantID: f.tenant, SessionID: f.session, SourceHash: domain.OrderSourceHash(f.tenant, f.session, "facebook:"+source),
		Status: domain.OrderIntentRecorded, CodeID: codeID, Quantity: qty, Platform: "facebook", AccountID: "page-1", AuthorID: author,
		OccurredAt: time.Now().UTC(),
	}
}

func mustRecord(t *testing.T, repo domain.OrderTrackingRepository, rec domain.OrderIntentRecord) domain.OrderIntentOutcome {
	t.Helper()
	out, err := repo.RecordOrderIntent(context.Background(), rec)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	return out
}

func readOrders(t *testing.T, repo domain.OrderTrackingRepository, f orderFixture) domain.OrderTrackingSnapshot {
	t.Helper()
	snap, err := repo.ReadOrderTracking(context.Background(), f.tenant, f.session, time.Now())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return snap
}

func TestOrderTrackingPostgresSettingsLifecycle(t *testing.T) {
	admin, repo := orderSetup(t)
	ctx := context.Background()
	f := seedOrderSession(t, admin, "")
	view, err := repo.GetOrderSettings(ctx, f.tenant, f.session, time.Now())
	if err != nil || view.Enabled || !view.Editable || len(view.Products) != 2 || len(view.Codes) != 0 || view.TrackingStartedAt != nil {
		t.Fatalf("fresh settings: %+v %v", view, err)
	}
	enableOrders(t, repo, f)
	view, err = repo.GetOrderSettings(ctx, f.tenant, f.session, time.Now())
	if err != nil || !view.Enabled || len(view.Codes) != 2 || view.Codes[0].Code != "A01" || view.Codes[0].ProductName != "Sản phẩm 1" ||
		view.TrackingStartedAt == nil || view.ExpiresAt == nil || view.ExpiresAt.Sub(*view.TrackingStartedAt) != 90*24*time.Hour {
		t.Fatalf("enabled settings: %+v %v", view, err)
	}
	// Pre-live: codes may be replaced.
	if _, err := repo.PutOrderSettings(ctx, f.tenant, f.session, domain.OrderSettingsInput{Enabled: true, Codes: []domain.OrderCodeInput{
		{SessionProductID: f.spA, Code: "B02"}, {SessionProductID: f.spB, Code: "A01"},
	}}, time.Now()); err != nil {
		t.Fatalf("swap codes pre-live: %v", err)
	}
	// A product of another session is refused.
	other := seedOrderSession(t, admin, f.tenant)
	if _, err := repo.PutOrderSettings(ctx, f.tenant, f.session, domain.OrderSettingsInput{Codes: []domain.OrderCodeInput{{SessionProductID: other.spA, Code: "C03"}}}, time.Now()); !errors.Is(err, domain.ErrOrderTrackingValidation) {
		t.Fatalf("foreign product must be refused, got %v", err)
	}
	// Live: only enabled/accepting may change.
	setOrderSessionStatus(t, admin, f, "live", 0)
	off := false
	view, err = repo.PutOrderSettings(ctx, f.tenant, f.session, domain.OrderSettingsInput{Enabled: true, Codes: []domain.OrderCodeInput{
		{SessionProductID: f.spA, Code: "B02"}, {SessionProductID: f.spB, Code: "A01", Accepting: &off},
	}}, time.Now())
	if err != nil || view.Editable || len(view.Codes) != 2 || view.Codes[1].Accepting {
		t.Fatalf("accepting toggle while live: %+v %v", view, err)
	}
	if _, err := repo.PutOrderSettings(ctx, f.tenant, f.session, domain.OrderSettingsInput{Enabled: true, Codes: []domain.OrderCodeInput{
		{SessionProductID: f.spA, Code: "A01"}, {SessionProductID: f.spB, Code: "B02"},
	}}, time.Now()); !errors.Is(err, domain.ErrOrderTrackingLocked) {
		t.Fatalf("changing codes while live must be locked, got %v", err)
	}
	setOrderSessionStatus(t, admin, f, "ended", time.Minute)
	if _, err := repo.PutOrderSettings(ctx, f.tenant, f.session, domain.OrderSettingsInput{}, time.Now()); !errors.Is(err, domain.ErrOrderTrackingLocked) {
		t.Fatalf("any change after the end must be locked, got %v", err)
	}
	if _, err := repo.GetOrderSettings(ctx, f.tenant, uuid.NewString(), time.Now()); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestOrderTrackingPostgresDedupeUnderParallelRequests(t *testing.T) {
	admin, repo := orderSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fresh := 0
	// 100 redeliveries of one comment plus 20 distinct viewers, all at once.
	for i := 0; i < 120; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := orderRecord(f, ids["A01"], "same-comment", "viewer-0", 2)
			if i >= 100 {
				rec = orderRecord(f, ids["A01"], fmt.Sprintf("c-%d", i), fmt.Sprintf("viewer-%d", i), 1)
			}
			out, err := repo.RecordOrderIntent(context.Background(), rec)
			if err != nil {
				t.Errorf("parallel record: %v", err)
				return
			}
			if !out.Duplicate && !out.Conflict {
				mu.Lock()
				fresh++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	snap := readOrders(t, repo, f)
	if fresh != 21 || snap.Watermark != 21 || snap.Session.RecordedComments != 21 || snap.Session.RecordedQuantity != 22 || snap.Session.KnownPeople != 21 {
		t.Fatalf("fresh=%d snapshot=%+v, want 21 results, quantity 22, 21 people", fresh, snap)
	}
	var results int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM order_intent_results WHERE session_id = $1`, f.session).Scan(&results); err != nil || results != 21 {
		t.Fatalf("results=%d err=%v", results, err)
	}
	// Same source, different content: ignored and counted as a conflict, never a second result.
	conflicting := orderRecord(f, ids["B02"], "same-comment", "viewer-0", 2)
	if out := mustRecord(t, repo, conflicting); !out.Conflict {
		t.Fatalf("conflict expected: %+v", out)
	}
	var conflicts int
	if err := admin.QueryRow(context.Background(), `SELECT source_conflicts FROM session_order_settings WHERE session_id = $1`, f.session).Scan(&conflicts); err != nil || conflicts != 1 {
		t.Fatalf("conflicts=%d err=%v", conflicts, err)
	}
}

func TestOrderTrackingPostgresPeopleRepeatAndQuantityChange(t *testing.T) {
	admin, repo := orderSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	steps := []struct {
		rec  domain.OrderIntentRecord
		want domain.OrderIntentStatus
	}{
		{orderRecord(f, ids["A01"], "s1", "viewer-1", 2), domain.OrderIntentRecorded},
		{orderRecord(f, ids["A01"], "s2", "viewer-1", 2), domain.OrderIntentRepeat},
		{orderRecord(f, ids["A01"], "s3", "viewer-1", 3), domain.OrderIntentRecorded},
		{orderRecord(f, ids["B02"], "s4", "viewer-1", 1), domain.OrderIntentRecorded},
		{orderRecord(f, ids["A01"], "s5", "viewer-2", 1), domain.OrderIntentRecorded},
	}
	info := orderRecord(f, "", "s6", "viewer-3", 0)
	info.Status, info.Reason = domain.OrderIntentNeedsInfo, "missing_code"
	steps = append(steps, struct {
		rec  domain.OrderIntentRecord
		want domain.OrderIntentStatus
	}{info, domain.OrderIntentNeedsInfo})
	for i, s := range steps {
		if out := mustRecord(t, repo, s.rec); out.Status != s.want || out.Duplicate {
			t.Fatalf("step %d: %+v, want %s", i, out, s.want)
		}
	}
	// Redelivery of the repeat and of the quantity change: still duplicates, nothing added.
	for _, i := range []int{1, 2} {
		if out := mustRecord(t, repo, steps[i].rec); !out.Duplicate {
			t.Fatalf("redelivery of step %d must be a duplicate: %+v", i, out)
		}
	}
	snap := readOrders(t, repo, f)
	if snap.Session.KnownPeople != 2 || snap.Session.RecordedComments != 4 || snap.Session.RecordedQuantity != 5 ||
		snap.Session.NeedsReview != 0 || snap.Session.NeedsInfo != 1 || snap.Session.HiddenComments != 0 || snap.Watermark != 6 {
		t.Fatalf("session stats: %+v watermark=%d", snap.Session, snap.Watermark)
	}
	if len(snap.PerCode) != 2 || snap.PerCode[0].Code != "A01" || snap.PerCode[0].KnownPeople != 2 || snap.PerCode[0].RecordedQuantity != 4 ||
		snap.PerCode[0].NeedsReview != 0 || snap.PerCode[1].KnownPeople != 1 || snap.PerCode[1].RecordedQuantity != 1 {
		t.Fatalf("per code: %+v", snap.PerCode)
	}
	// Privacy: the tables hold no author id, name or text, and the person key is a 32-byte HMAC.
	var leaked int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM order_intent_claims WHERE session_id = $1 AND (position('viewer'::bytea in actor_key) > 0 OR octet_length(actor_key) <> 32)`, f.session).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("actor keys must be opaque: leaked=%d err=%v", leaked, err)
	}
}

// latestQuantitySetup is a live session with codes A01/B02 enabled; the tests below record into it.
func latestQuantitySetup(t *testing.T) (domain.OrderTrackingRepository, orderFixture, map[string]string) {
	t.Helper()
	admin, repo := orderSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	return repo, f, ids
}

func requireInt(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %d, want %d", what, got, want)
	}
}

func TestOrderTrackingPostgresRaisingTheQuantityKeepsTheLatest(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 5))
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 5)
}

func TestOrderTrackingPostgresLoweringTheQuantityKeepsTheLatest(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 5))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 2))
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 2)
}

func TestOrderTrackingPostgresLoweringTheQuantityUpdatesThePerCodeTotal(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 5))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 2))
	requireInt(t, "A01 recorded_quantity", readOrders(t, repo, f).PerCode[0].RecordedQuantity, 2)
}

func TestOrderTrackingPostgresChangedQuantityIsRecordedNotSentToReview(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	out := mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 5))
	if out.Status != domain.OrderIntentRecorded {
		t.Fatalf("status = %s, want recorded", out.Status)
	}
}

func TestOrderTrackingPostgresChangedQuantityLeavesNeedsReviewEmpty(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 5))
	requireInt(t, "needs_review", readOrders(t, repo, f).Session.NeedsReview, 0)
}

func TestOrderTrackingPostgresChangedQuantityDoesNotCountThePersonTwice(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 5))
	requireInt(t, "known_people", readOrders(t, repo, f).Session.KnownPeople, 1)
}

func TestOrderTrackingPostgresSameQuantityAgainIsARepeat(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	out := mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 2))
	if out.Status != domain.OrderIntentRepeat {
		t.Fatalf("status = %s, want repeat", out.Status)
	}
}

func TestOrderTrackingPostgresSameQuantityAgainChangesNoTotal(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 2))
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 2)
}

func TestOrderTrackingPostgresOnePersonChangingTheQuantityLeavesAnotherPersonsIntact(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "a1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "b1", "viewer-2", 3))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "a2", "viewer-1", 4))
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 7)
}

func TestOrderTrackingPostgresRedeliveryOfTheUpdatingCommentIsNotCountedAgain(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	update := orderRecord(f, ids["A01"], "c2", "viewer-1", 5)
	mustRecord(t, repo, update)
	mustRecord(t, repo, update)
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 5)
}

func TestOrderTrackingPostgresRedeliveryOfTheUpdatingCommentIsADuplicate(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	update := orderRecord(f, ids["A01"], "c2", "viewer-1", 5)
	mustRecord(t, repo, update)
	if out := mustRecord(t, repo, update); !out.Duplicate {
		t.Fatalf("redelivery must be a duplicate: %+v", out)
	}
}

func TestOrderTrackingPostgresRedeliveryOfTheSupersededCommentDoesNotRevertTheQuantity(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	first := orderRecord(f, ids["A01"], "c1", "viewer-1", 2)
	mustRecord(t, repo, first)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 5))
	mustRecord(t, repo, first)
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 5)
}

func TestOrderTrackingPostgresChangingTheQuantityTwiceKeepsTheLastOne(t *testing.T) {
	repo, f, ids := latestQuantitySetup(t)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c1", "viewer-1", 2))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c2", "viewer-1", 9))
	mustRecord(t, repo, orderRecord(f, ids["A01"], "c3", "viewer-1", 4))
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, 4)
}

func TestOrderTrackingPostgresParallelQuantityChangesKeepTheTotalEqualToTheClaim(t *testing.T) {
	admin, repo := orderSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := repo.RecordOrderIntent(context.Background(), orderRecord(f, ids["A01"], fmt.Sprintf("p-%d", i), "viewer-1", i%10+1))
			if err != nil {
				t.Errorf("parallel record: %v", err)
			}
		}(i)
	}
	wg.Wait()
	var claimed int
	if err := admin.QueryRow(context.Background(), `SELECT quantity FROM order_intent_claims WHERE session_id = $1`, f.session).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	requireInt(t, "recorded_quantity", readOrders(t, repo, f).Session.RecordedQuantity, claimed)
}

func TestOrderTrackingPostgresHiddenAuthorCountsComments(t *testing.T) {
	admin, repo := orderSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	mustRecord(t, repo, orderRecord(f, ids["A01"], "k1", "viewer-1", 1))
	for _, source := range []string{"h1", "h2"} {
		hidden := orderRecord(f, ids["A01"], source, "facebook-hidden:"+source, 1)
		hidden.Hidden = true
		if out := mustRecord(t, repo, hidden); out.Status != domain.OrderIntentRecorded {
			t.Fatalf("hidden author: %+v", out)
		}
	}
	snap := readOrders(t, repo, f)
	if snap.Session.HiddenComments != 2 || snap.Session.RecordedComments != 3 || snap.Session.KnownPeople != 1 {
		t.Fatalf("hidden authors are comments, never people: %+v", snap.Session)
	}
	var claims, hiddenResults int
	if err := admin.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM order_intent_claims WHERE session_id = $1),
		(SELECT count(*) FROM order_intent_results WHERE session_id = $1 AND identity_mode = 'hidden')`, f.session).Scan(&claims, &hiddenResults); err != nil || claims != 1 || hiddenResults != 2 {
		t.Fatalf("claims=%d hidden=%d err=%v", claims, hiddenResults, err)
	}
}

func TestOrderTrackingPostgresRowLevelSecurityIsolatesTenants(t *testing.T) {
	admin, repo := orderSetup(t)
	ctx := context.Background()
	a := seedOrderSession(t, admin, "")
	a2 := seedOrderSession(t, admin, a.tenant) // never configured: a settings row for it is FK-valid
	b := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, a)
	setOrderSessionStatus(t, admin, a, "live", 0)
	mustRecord(t, repo, orderRecord(a, ids["A01"], "x1", "viewer-1", 1))

	// The repository given tenant B never sees tenant A's session.
	if _, err := repo.ReadOrderTracking(ctx, b.tenant, a.session, time.Now()); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("cross-tenant read: %v", err)
	}
	if _, err := repo.PutOrderSettings(ctx, b.tenant, a.session, domain.OrderSettingsInput{}, time.Now()); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("cross-tenant write: %v", err)
	}
	if cfg, err := repo.LoadOrderIngestConfig(ctx, b.tenant, a.session); err != nil || cfg.Enabled || len(cfg.Codes) != 0 {
		t.Fatalf("cross-tenant config: %+v %v", cfg, err)
	}
	cross := orderRecord(a, ids["A01"], "x2", "viewer-9", 1)
	cross.TenantID = b.tenant
	if out := mustRecord(t, repo, cross); out.Skipped != "not_configured" {
		t.Fatalf("cross-tenant ingest must do nothing: %+v", out)
	}
	// Raw SQL as the restricted role: no tenant context sees nothing, tenant B sees nothing of A.
	app := orderPool(t, "LIVENTO_ORDER_TEST_APP_DATABASE_URL")
	for _, tenant := range []string{"", b.tenant} {
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"session_order_settings", "session_order_codes", "order_intent_results", "order_intent_claims", "order_intent_stats"} {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE session_id = $1`, a.session).Scan(&n); err != nil || n != 0 {
				t.Fatalf("tenant %q sees %d rows of %s (err=%v)", tenant, n, table, err)
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_order_settings (tenant_id, session_id) VALUES ($1, $2)`, a.tenant, a2.session); err == nil {
			t.Fatal("RLS WITH CHECK must refuse a row of another tenant")
		}
		_ = tx.Rollback(ctx)
	}
}

func TestOrderTrackingPostgresWindowTTLAndRetention(t *testing.T) {
	admin, repo := orderSetup(t)
	ctx := context.Background()
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)
	early := orderRecord(f, ids["A01"], "early", "viewer-1", 1)
	early.OccurredAt = time.Now().Add(-time.Hour)
	if out := mustRecord(t, repo, early); out.Skipped != "before_tracking" {
		t.Fatalf("comments before tracking started are never counted: %+v", out)
	}
	mustRecord(t, repo, orderRecord(f, ids["A01"], "t1", "viewer-1", 1))

	// Tracking started 30 h ago, the session ended 25 h ago: late deliveries are no longer counted.
	orderExec(t, admin, `UPDATE session_order_settings SET tracking_started_at = now() - interval '30 hours',
		expires_at = now() - interval '30 hours' + interval '90 days' WHERE session_id = $1`, f.session)
	setOrderSessionStatus(t, admin, f, "ended", 25*time.Hour)
	late := orderRecord(f, ids["B02"], "late", "viewer-2", 1)
	late.OccurredAt = time.Now().Add(-25*time.Hour - time.Minute)
	if out := mustRecord(t, repo, late); out.Skipped != "drain_window_closed" {
		t.Fatalf("drain window: %+v", out)
	}
	// Ingest in another live session of the same tenant purges the ended session's person keys.
	g := seedOrderSession(t, admin, f.tenant)
	gids := enableOrders(t, repo, g)
	setOrderSessionStatus(t, admin, g, "live", 0)
	mustRecord(t, repo, orderRecord(g, gids["A01"], "g1", "viewer-1", 1))
	var claims int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM order_intent_claims WHERE session_id = $1`, f.session).Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("claims of a session ended > 24 h ago must be purged: %d %v", claims, err)
	}
	if snap := readOrders(t, repo, f); snap.Session.KnownPeople != 1 {
		t.Fatalf("the frozen distinct count must survive the purge: %+v", snap.Session)
	}
	// The sweep runs as the restricted NON-owner role (EXECUTE on the definer function) and still purges across
	// tenants: the per-session secret now, expired results below.
	if ok, err := repo.CanSweepOrderTracking(ctx); err != nil || !ok {
		t.Fatalf("the app role must be able to sweep: %v %v", ok, err)
	}
	if counts, err := repo.SweepOrderTracking(ctx, time.Now()); err != nil || counts.SecretsCleared < 1 {
		t.Fatalf("sweep: %+v %v", counts, err)
	}
	var secretLeft bool
	if err := admin.QueryRow(ctx, `SELECT secret IS NOT NULL FROM session_order_settings WHERE session_id = $1`, f.session).Scan(&secretLeft); err != nil || secretLeft {
		t.Fatalf("secret must be purged 24 h after the end: %v %v", secretLeft, err)
	}
	orderExec(t, admin, `UPDATE session_order_settings SET tracking_started_at = now() - interval '91 days', expires_at = now() - interval '1 day' WHERE session_id = $1`, f.session)
	orderExec(t, admin, `UPDATE order_intent_results SET expires_at = now() - interval '1 day' WHERE session_id = $1`, f.session)
	if _, err := repo.ReadOrderTracking(ctx, f.tenant, f.session, time.Now()); !errors.Is(err, domain.ErrOrderTrackingExpired) {
		t.Fatalf("expired read must be 410: %v", err)
	}
	// Retention expiry alone (session g is still live) also purges person keys and the secret.
	orderExec(t, admin, `UPDATE session_order_settings SET tracking_started_at = now() - interval '91 days', expires_at = now() - interval '1 day' WHERE session_id = $1`, g.session)
	if counts, err := repo.SweepOrderTracking(ctx, time.Now()); err != nil || counts.ResultsDeleted < 1 || counts.ClaimsDeleted < 1 || counts.SecretsCleared < 1 {
		t.Fatalf("sweep: %+v %v", counts, err)
	}
	var gClaims int
	var gSecret bool
	if err := admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM order_intent_claims WHERE session_id = $1),
		(SELECT secret IS NOT NULL FROM session_order_settings WHERE session_id = $1)`, g.session).Scan(&gClaims, &gSecret); err != nil || gClaims != 0 || gSecret {
		t.Fatalf("expired retention must purge keys: claims=%d secret=%v err=%v", gClaims, gSecret, err)
	}
	var results int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM order_intent_results WHERE session_id = $1`, f.session).Scan(&results); err != nil || results != 0 {
		t.Fatalf("expired results must be deleted: %d %v", results, err)
	}
	// Codes cannot be replaced pre-live once results exist for the session.
	h := seedOrderSession(t, admin, f.tenant)
	hids := enableOrders(t, repo, h)
	setOrderSessionStatus(t, admin, h, "live", 0)
	mustRecord(t, repo, orderRecord(h, hids["A01"], "h1", "viewer-1", 1))
	setOrderSessionStatus(t, admin, h, "ready", 0)
	if _, err := repo.PutOrderSettings(ctx, h.tenant, h.session, domain.OrderSettingsInput{Enabled: true, Codes: []domain.OrderCodeInput{{SessionProductID: h.spA, Code: "Z09"}}}, time.Now()); !errors.Is(err, domain.ErrOrderTrackingLocked) {
		t.Fatalf("codes with recorded results must stay: %v", err)
	}
	// A caller cannot purge live data by passing a future time: the function clamps to the database clock.
	if _, err := repo.SweepOrderTracking(ctx, time.Now().Add(200*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var hResults, hClaims int
	if err := admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM order_intent_results WHERE session_id = $1),
		(SELECT count(*) FROM order_intent_claims WHERE session_id = $1)`, h.session).Scan(&hResults, &hClaims); err != nil || hResults != 1 || hClaims != 1 {
		t.Fatalf("a future p_now must not purge live data: results=%d claims=%d err=%v", hResults, hClaims, err)
	}
}
