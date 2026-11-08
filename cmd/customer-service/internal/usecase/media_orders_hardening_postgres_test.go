package usecase

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/storage"
)

// Review hardening of the media orders: money intents, immutable files, hidden redo results, atomic purge claims.

func (e *mediaEnv) intentStates(orderID string) string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT state FROM media_order_intents WHERE order_id=$1 ORDER BY attempt`, orderID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		states = append(states, s)
	}
	return strings.Join(states, ",")
}

func orderIDFor(tenant, key string) string {
	return uuid.NewSHA1(mediaIDNamespace, []byte(tenant+":"+key)).String()
}

// failOnce fails the first InsertMediaOrder after the database did NOT write anything.
type failOnce struct {
	MediaOrderStore
	failed atomic.Bool
}

func (f *failOnce) InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, attempt int, p map[string]domain.MediaFileProof) error {
	if f.failed.CompareAndSwap(false, true) {
		return errors.New("database unavailable")
	}
	return f.MediaOrderStore.InsertMediaOrder(ctx, o, attempt, p)
}

func TestMediaRetryAfterRefundedFailureChargesAgainExactlyOnce(t *testing.T) {
	e := newMediaEnv(t, 100)
	e.m.store = &failOnce{MediaOrderStore: e.repo}
	f := e.upload(500, "image/jpeg")
	if _, _, err := e.submit("retry-key-1", 2, f); err == nil {
		t.Fatal("first attempt must fail")
	}
	id := orderIDFor(e.tenant, "retry-key-1")
	if e.wallet.Balance() != 100 || e.intentStates(id) != "refunded" {
		t.Fatalf("after the failure: balance=%d intents=%s", e.wallet.Balance(), e.intentStates(id))
	}
	o, replayed, err := e.submit("retry-key-1", 2, f)
	if err != nil || replayed {
		t.Fatalf("retry: %v replayed=%v", err, replayed)
	}
	if e.wallet.Balance() != 90 || o.ConsumeKey != "media-order:"+id+":2" || e.intentStates(id) != "refunded,completed" {
		t.Fatalf("retry must charge once with a NEW key: balance=%d key=%s intents=%s", e.wallet.Balance(), o.ConsumeKey, e.intentStates(id))
	}
	if len(e.wallet.consumed) != 2 || len(e.wallet.refunded) != 1 {
		t.Fatalf("consumed=%v refunded=%v", e.wallet.consumed, e.wallet.refunded)
	}
	// Cancelling returns exactly the credit of the attempt that created the order.
	if _, err = e.m.Cancel(context.Background(), e.tenant, e.user, o.ID); err != nil || e.wallet.Balance() != 100 {
		t.Fatalf("cancel: %v balance=%d", err, e.wallet.Balance())
	}
}

func TestMediaSweeperRefundsAChargeThatNeverGotAnOrder(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o := &domain.MediaOrder{ID: uuid.NewString(), TenantID: e.tenant, CreatedBy: e.user, OrderType: "photo", Quantity: 2, CreditAmount: 10,
		IdempotencyKey: "crash-key-1", RequestHash: "h"}
	attempt, err := e.repo.BeginMediaIntent(ctx, o, "customer:"+e.user)
	if err != nil || attempt != 1 {
		t.Fatal(err)
	}
	key := domain.MediaConsumeKey(o.ID, attempt)
	if err = e.wallet.ConsumeWallet(ctx, e.tenant, 10, key, "customer:x", "r"); err != nil {
		t.Fatal(err)
	}
	_, _ = e.repo.SetMediaIntentState(ctx, e.tenant, o.ID, attempt, domain.IntentConsumed)
	// Fresh attempts are left alone: the request may still be running.
	if refunds, _, _ := e.m.Sweep(ctx); refunds != 0 || e.wallet.Balance() != 90 {
		t.Fatalf("a fresh intent must not be touched: refunds=%d balance=%d", refunds, e.wallet.Balance())
	}
	e.exec(`UPDATE media_order_intents SET updated_at = now() - interval '1 hour' WHERE order_id=$1`, o.ID)
	if refunds, _, err := e.m.Sweep(ctx); err != nil || refunds != 1 || e.wallet.Balance() != 100 || e.intentStates(o.ID) != "refunded" {
		t.Fatalf("crash recovery: refunds=%d err=%v balance=%d intents=%s", refunds, err, e.wallet.Balance(), e.intentStates(o.ID))
	}
	if _, _, err := e.m.Sweep(ctx); err != nil || e.wallet.Balance() != 100 || len(e.wallet.refunded) != 1 {
		t.Fatalf("a second pass must not refund again: balance=%d refunds=%d", e.wallet.Balance(), len(e.wallet.refunded))
	}
	// An attempt that never reached the wallet is just closed.
	p := &domain.MediaOrder{ID: uuid.NewString(), TenantID: e.tenant, CreatedBy: e.user, OrderType: "photo", Quantity: 1, CreditAmount: 5, IdempotencyKey: "crash-key-2", RequestHash: "h"}
	if _, err = e.repo.BeginMediaIntent(ctx, p, "customer:x"); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE media_order_intents SET updated_at = now() - interval '1 hour' WHERE order_id=$1`, p.ID)
	if _, _, err := e.m.Sweep(ctx); err != nil || e.wallet.Balance() != 100 || e.intentStates(p.ID) != "refunded" {
		t.Fatalf("pending attempt: %v balance=%d intents=%s", err, e.wallet.Balance(), e.intentStates(p.ID))
	}
}

// committedThenError performs the real insert and then reports a failure, like a connection lost after COMMIT.
type committedThenError struct{ MediaOrderStore }

func (c committedThenError) InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, attempt int, p map[string]domain.MediaFileProof) error {
	if err := c.MediaOrderStore.InsertMediaOrder(ctx, o, attempt, p); err != nil {
		return err
	}
	return errors.New("connection reset after commit")
}

func TestMediaAmbiguousCommitIsNotRefundedAndSweeperDoesNotDoubleRefund(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	e.m.store = committedThenError{e.repo}
	o, replayed, err := e.submit("ambiguous-key-1", 2, e.upload(500, "image/png"))
	if err != nil || !replayed || o == nil {
		t.Fatalf("an order that exists must be returned, not refunded: %v replayed=%v", err, replayed)
	}
	if e.wallet.Balance() != 90 || len(e.wallet.refunded) != 0 || e.intentStates(o.ID) != "completed" {
		t.Fatalf("balance=%d refunds=%d intents=%s", e.wallet.Balance(), len(e.wallet.refunded), e.intentStates(o.ID))
	}
	// Even if the intent were left open, an existing order wins over a refund.
	e.exec(`UPDATE media_order_intents SET state='consumed', updated_at = now() - interval '1 hour' WHERE order_id=$1`, o.ID)
	if refunds, _, err := e.m.Sweep(ctx); err != nil || refunds != 0 || e.wallet.Balance() != 90 || e.intentStates(o.ID) != "completed" {
		t.Fatalf("sweep: refunds=%d err=%v balance=%d intents=%s", refunds, err, e.wallet.Balance(), e.intentStates(o.ID))
	}
}

func TestMediaWalletRefusalClosesTheAttemptAndALaterRetryWorks(t *testing.T) {
	e := newMediaEnv(t, 4)
	f := e.upload(100, "image/jpeg")
	if _, _, err := e.submit("poor-key-1", 1, f); !errors.Is(err, domain.ErrCreditInsufficient) {
		t.Fatal(err)
	}
	id := orderIDFor(e.tenant, "poor-key-1")
	if e.intentStates(id) != "refunded" {
		t.Fatalf("intents=%s", e.intentStates(id))
	}
	e.wallet.mu.Lock()
	e.wallet.balance = 50
	e.wallet.mu.Unlock()
	if o, _, err := e.submit("poor-key-1", 1, f); err != nil || e.wallet.Balance() != 45 || !strings.HasSuffix(o.ConsumeKey, ":2") {
		t.Fatalf("retry after top-up: %v balance=%d", err, e.wallet.Balance())
	}
}

func TestMediaSealedFilesAreImmutableCopies(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(2000, "image/jpeg")
	var upload string
	_ = e.pool.QueryRow(context.Background(), `SELECT object_key FROM media_order_files WHERE id=$1`, f).Scan(&upload)
	o, _, err := e.submit("seal-key-1", 1, f)
	if err != nil {
		t.Fatal(err)
	}
	var final, etagSet string
	_ = e.pool.QueryRow(context.Background(), `SELECT object_key, COALESCE(etag,'') FROM media_order_files WHERE id=$1`, f).Scan(&final, &etagSet)
	if final == upload || !strings.Contains(final, "/"+o.ID+"/in/") {
		t.Fatalf("the stored key must be the sealed copy, got %s (upload %s)", final, upload)
	}
	if _, still := e.objects.objects[upload]; still {
		t.Fatal("the browser-writable upload object must be deleted after the order is committed")
	}
	// A late PUT to the old upload key (the presigned URL is replayable) changes nothing the order points at.
	e.objects.mu.Lock()
	e.objects.objects[upload] = storage.ObjectInfo{Size: domain.MaxInputBytes * 5, ContentType: "image/jpeg"}
	e.objects.mu.Unlock()
	if info := e.objects.objects[final]; info.Size != 2000 {
		t.Fatalf("the sealed copy must keep its checked size, got %d", info.Size)
	}
}

func TestMediaSwapBetweenCheckAndCopyIsCaughtOnTheCopy(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(2000, "image/jpeg")
	e.objects.onCopy = func(src string, objects map[string]storage.ObjectInfo) {
		// The browser overwrites the object after the HEAD check and before the copy.
		objects[src] = storage.ObjectInfo{Size: domain.MaxInputBytes + 1, ContentType: "image/jpeg"}
	}
	if _, _, err := e.submit("swap-key-1", 1, f); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("the copy must be re-validated: %v", err)
	}
	if e.wallet.Balance() != 100 || e.wallet.consumeHits != 0 {
		t.Fatal("nothing may be charged")
	}
}

func TestMediaRedoResultsStayHiddenUntilTheNextDelivery(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	first, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	var firstResult string
	for _, f := range first.Files {
		if f.Role == "result" {
			firstResult = f.ID
		}
	}
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "image_defect", "", []string{firstResult}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.DecideFix(ctx, o.ID, op, true, ""); err != nil {
		t.Fatal(err)
	}
	// The team attaches a replacement while the redo is open.
	tk, _ := e.m.ResultUpload(ctx, o.ID, op, "new.png", "image/png", 7000)
	e.put(tk.FileID, 7000, "image/png")
	before, _ := e.m.TeamGet(ctx, o.ID)
	after, err := e.m.AttachResults(ctx, o.ID, op, []string{tk.FileID})
	if err != nil || after.Version <= before.Version {
		t.Fatalf("attaching results must bump the version: %v %d -> %d", err, before.Version, after.Version)
	}
	mine, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	for _, f := range mine.Files {
		if f.ID == tk.FileID {
			t.Fatal("a replacement result must stay hidden from the customer until it is delivered")
		}
	}
	if _, err = e.m.Download(ctx, e.tenant, o.ID, tk.FileID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("download of an undelivered result: %v", err)
	}
	if _, err = e.m.Download(ctx, "", o.ID, tk.FileID); err != nil {
		t.Fatalf("the team can download its own upload: %v", err)
	}
	if _, err = e.m.Download(ctx, e.tenant, o.ID, firstResult); err != nil {
		t.Fatalf("the delivered result stays available: %v", err)
	}
	if _, err = e.m.Deliver(ctx, o.ID, op, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = e.m.Download(ctx, e.tenant, o.ID, tk.FileID); err != nil {
		t.Fatalf("after the new delivery: %v", err)
	}
}

func TestMediaNeedsInfoDuringAnAcceptedRedoReturnsToRedo(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "not_per_form", "", nil); err != nil {
		t.Fatal(err)
	}
	_, _ = e.m.DecideFix(ctx, o.ID, op, true, "")
	if _, err := e.m.NeedsInfo(ctx, o.ID, op, "Màu nào?"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Reply(ctx, e.tenant, e.user, o.ID, "Màu đỏ", nil); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.m.TeamGet(ctx, o.ID)
	if cur.Status != "redo_in_progress" {
		t.Fatalf("got %s", cur.Status)
	}
}

func TestMediaFixRequestAndRejectionBumpTheVersion(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	v0, _ := e.m.TeamGet(ctx, o.ID)
	_, _ = e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "file_broken", "", nil)
	v1, _ := e.m.TeamGet(ctx, o.ID)
	_, _ = e.m.DecideFix(ctx, o.ID, op, false, "Không đúng")
	v2, _ := e.m.TeamGet(ctx, o.ID)
	if !(v1.Version > v0.Version && v2.Version > v1.Version) {
		t.Fatalf("versions %d %d %d", v0.Version, v1.Version, v2.Version)
	}
}

func (e *mediaEnv) agedPending(contentType string) domain.MediaOrderFile {
	e.t.Helper()
	id := e.upload(100, contentType)
	e.exec(`UPDATE media_order_files SET created_at = now() - interval '2 days' WHERE id=$1`, id)
	files, err := e.repo.PendingMediaFiles(context.Background(), e.tenant, "", "input", []string{id})
	if err != nil || len(files) != 1 {
		e.t.Fatalf("%v %d", err, len(files))
	}
	return files[0]
}

// The sweeper purges an old upload just before the submit attaches it: the attach must fail, the charge be refunded.
type purgeBeforeIntent struct {
	MediaOrderStore
	purge func()
}

func (c purgeBeforeIntent) BeginMediaIntent(ctx context.Context, o *domain.MediaOrder, actor string) (int, error) {
	c.purge()
	return c.MediaOrderStore.BeginMediaIntent(ctx, o, actor)
}

func noDelete(context.Context) error { return nil }

func TestMediaSubmitVersusSweeperRaceIsDeterministic(t *testing.T) {
	ctx := context.Background()
	// A: the sweeper purges first -> the later attach fails and nothing stays charged.
	e := newMediaEnv(t, 100)
	f := e.agedPending("image/png")
	e.m.store = purgeBeforeIntent{e.repo, func() {
		if ok, err := e.repo.PurgeMediaFile(ctx, f, 24*time.Hour, noDelete); err != nil || !ok {
			t.Fatalf("purge: %v %v", ok, err)
		}
	}}
	if _, _, err := e.submit("race-key-1", 1, f.ID); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("attach after the purge must fail: %v", err)
	}
	if e.wallet.Balance() != 100 || e.count(`SELECT count(*) FROM media_orders WHERE tenant_id=$1`, e.tenant) != 0 {
		t.Fatalf("no order and no charge expected: balance=%d", e.wallet.Balance())
	}
	// B: the submit attaches first -> the sweeper's stale view of the file no longer purges it.
	e2 := newMediaEnv(t, 100)
	g := e2.agedPending("image/png")
	if _, _, err := e2.submit("race-key-2", 1, g.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := e2.repo.PurgeMediaFile(ctx, g, 24*time.Hour, noDelete); err != nil || ok {
		t.Fatalf("an attached file must not be purged: %v %v", ok, err)
	}
}

// waitForLockWaiter blocks until some backend waits for a lock (a condition, not a sleep for correctness).
func (e *mediaEnv) waitForLockWaiter() {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if e.count(`SELECT count(*) FROM pg_locks WHERE NOT granted`) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("nobody is waiting for the lock")
}

// Retention versus acceptance: the acceptance holds the order row lock (uncommitted) and has cleared purge_after; the sweeper's
// purge must wait for it and, once it commits, find nothing to delete.
func TestMediaRetentionWaitsForAFixAcceptanceHoldingTheOrderLock(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	e.exec(`UPDATE media_orders SET purge_after = now() - interval '1 minute' WHERE id=$1`, o.ID)
	cands, err := e.repo.MediaPurgeCandidates(ctx, 24*time.Hour, 50)
	if err != nil || len(cands) < 2 {
		t.Fatalf("candidates: %d %v", len(cands), err)
	}
	acceptance, err := e.pool.Begin(ctx) // what DecideMediaFix does: lock the order, clear the retention
	if err != nil {
		t.Fatal(err)
	}
	defer acceptance.Rollback(ctx)
	if _, err = acceptance.Exec(ctx, `SELECT 1 FROM media_orders WHERE id=$1 FOR UPDATE`, o.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = acceptance.Exec(ctx, `UPDATE media_orders SET status='redo_in_progress', purge_after=NULL WHERE id=$1`, o.ID); err != nil {
		t.Fatal(err)
	}
	var deletes atomic.Int32
	done := make(chan bool, 1)
	go func() {
		ok, _ := e.repo.PurgeMediaFile(ctx, cands[0], 24*time.Hour, func(context.Context) error { deletes.Add(1); return nil })
		done <- ok
	}()
	e.waitForLockWaiter()
	if err = acceptance.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if ok := <-done; ok || deletes.Load() != 0 {
		t.Fatalf("a purge that waited for the acceptance must not delete: ok=%v deletes=%d", ok, deletes.Load())
	}
	for _, f := range cands {
		if ok, _ := e.repo.PurgeMediaFile(ctx, f, 24*time.Hour, func(context.Context) error { deletes.Add(1); return nil }); ok {
			t.Fatal("no file of the order may be purged after the acceptance")
		}
	}
	if deletes.Load() != 0 || e.count(`SELECT count(*) FROM media_order_files WHERE order_id=$1 AND status='ready'`, o.ID) < 2 {
		t.Fatal("the files of the order must still be ready")
	}
}

func TestMediaSweeperCoversUnattachedResultUploadsAndSurvivesOneFailingKey(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	stale, _ := e.m.ResultUpload(ctx, o.ID, op, "never-attached.png", "image/png", 10) // a result upload row WITH an order id
	bad := e.agedPending("image/png")
	good := e.agedPending("image/png")
	e.exec(`UPDATE media_order_files SET created_at = now() - interval '2 days' WHERE id=$1`, stale.FileID)
	e.put(stale.FileID, 10, "image/png")
	e.objects.failDelete = map[string]bool{}
	var badKey string
	_ = e.pool.QueryRow(ctx, `SELECT object_key FROM media_order_files WHERE id=$1`, bad.ID).Scan(&badKey)
	e.objects.failDelete[badKey] = true
	_, files, err := e.m.Sweep(ctx)
	if err != nil || files != 2 {
		t.Fatalf("the failing key must not abort the batch: files=%d err=%v", files, err)
	}
	status := func(id string) (s string) {
		_ = e.pool.QueryRow(ctx, `SELECT status FROM media_order_files WHERE id=$1`, id).Scan(&s)
		return s
	}
	if status(stale.FileID) != "deleted" || status(good.ID) != "deleted" || status(bad.ID) != "pending" {
		t.Fatalf("stale=%s good=%s bad=%s", status(stale.FileID), status(good.ID), status(bad.ID))
	}
	e.objects.failDelete = nil
	if _, files, _ = e.m.Sweep(ctx); files != 1 || status(bad.ID) != "deleted" {
		t.Fatalf("the released file is retried: files=%d status=%s", files, status(bad.ID))
	}
}

func TestMediaEventsCannotBeTruncatedAndMigration108IsRerunnable(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `TRUNCATE media_order_events`); err == nil {
		t.Fatal("TRUNCATE must be refused")
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, name := range []string{"000108_media_orders_hardening.up.sql", "000108_media_orders_hardening.up.sql", "000108_media_orders_hardening.down.sql", "000108_media_orders_hardening.up.sql"} {
		raw, err := os.ReadFile("../../../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err = tx.Exec(ctx, `TRUNCATE media_order_events`); err == nil {
		t.Fatal("the guard must exist after the up/down/up cycle")
	}
}

func TestMediaRefundedOrderHidesDeliveredResultsFromTheCustomer(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	d, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	var input, result string
	for _, f := range d.Files {
		if f.Role == "result" {
			result = f.ID
		} else {
			input = f.ID
		}
	}
	if _, err := e.m.Download(ctx, e.tenant, o.ID, result); err != nil {
		t.Fatalf("before the refund: %v", err)
	}
	if _, err := e.m.Refund(ctx, o.ID, op, "Hoàn tiền theo yêu cầu"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Download(ctx, e.tenant, o.ID, result); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a refunded order must not give out its results: %v", err)
	}
	after, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	for _, f := range after.Files {
		if f.Role == "result" {
			t.Fatal("results must not be listed for a refunded order")
		}
	}
	if _, err := e.m.Download(ctx, e.tenant, o.ID, input); err != nil {
		t.Fatalf("the customer's own photos stay downloadable: %v", err)
	}
	if _, err := e.m.Download(ctx, "", o.ID, result); err != nil {
		t.Fatalf("the team can still see what it delivered: %v", err)
	}
}

// After EVERY migration the audit route CHECK holds the routes of the other groups and ours (000107 reads the live
// constraint instead of replacing it with a fixed list).
func TestMediaAuditRouteCheckComposesWithOtherGroupsAfterAllMigrations(t *testing.T) {
	e := newMediaEnv(t, 1)
	var def string
	if err := e.pool.QueryRow(context.Background(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname='platform_admin_audit_route_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"dashboard", "unknown", "credit-commands", "tts-endpoint", "tts-commands", "plans", "plan-commands", "tenant-wallets", "media-orders", "media-order-commands"} {
		if !strings.Contains(def, "'"+route+"'") {
			t.Errorf("route %s is missing from the audit CHECK after all migrations", route)
		}
	}
}
