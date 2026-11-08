package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/storage"
)

// Real-Postgres suite of the manual photo/video orders (set LIVENTO_M3_TEST_DATABASE_URL to a database migrated with the
// full chain, 000106 included). The wallet and object storage are fakes with the real contracts (idempotent keys, HEAD).

type mediaWallet struct {
	mu          sync.Mutex
	bal         map[string]int64 // unit balance per kind: photo, video
	kinds       map[string]string
	consumed    map[string]int64
	refunded    map[string]bool
	fenced      map[string]bool
	consumeHits int
	failRefunds int
}

// newMediaWallet starts with `photo` photo units and no video units; tests that order videos call setBalance.
func newMediaWallet(photo int64) *mediaWallet {
	return &mediaWallet{bal: map[string]int64{"photo": photo, "video": 0}, kinds: map[string]string{}, consumed: map[string]int64{}, refunded: map[string]bool{}, fenced: map[string]bool{}}
}

func (w *mediaWallet) setBalance(kind string, n int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.bal[kind] = n
}

func (w *mediaWallet) ConsumeWallet(_ context.Context, kind, _ string, amount int64, key, _, _ string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.consumeHits++
	if old, ok := w.consumed[key]; ok {
		if old != amount {
			return domain.ErrIdempotencyConflict
		}
		return nil
	}
	if w.fenced[key] {
		return domain.ErrUnitsFenced
	}
	if w.bal[kind] < amount {
		return domain.ErrUnitsInsufficient // the usage-service answer; the use case names the kind
	}
	w.bal[kind] -= amount
	w.kinds[key] = kind
	w.consumed[key] = amount
	return nil
}

func (w *mediaWallet) RefundWallet(_ context.Context, kind, _, consumeKey string, amount int64, refundKey, _, _ string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.refunded[refundKey] {
		return nil
	}
	if w.failRefunds > 0 {
		w.failRefunds--
		return domain.ErrUnitsUnavailable
	}
	if _, ok := w.consumed[consumeKey]; !ok || w.kinds[consumeKey] != kind {
		w.fenced[consumeKey] = true // like the real wallet: a refund of a missing consumption fences the key
		return domain.ErrNotFound
	}
	if w.consumed[consumeKey] != amount {
		return errors.New("refund exceeds consumption")
	}
	w.bal[kind] += amount // back to the SAME kind it was taken from
	w.refunded[refundKey] = true
	return nil
}

func (w *mediaWallet) Balance() int64 { return w.BalanceOf("photo") }
func (w *mediaWallet) BalanceOf(kind string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bal[kind]
}

type mediaObjects struct {
	mu         sync.Mutex
	objects    map[string]storage.ObjectInfo
	deleted    []string
	failDelete map[string]bool
	onCopy     func(src string, objects map[string]storage.ObjectInfo)
	afterCopy  func(src, dst string)
}

func (o *mediaObjects) GeneratePresignedUploadURLWithSize(_ context.Context, key, ct string, size int64, _ time.Duration) (string, error) {
	return fmt.Sprintf("https://s3.test/put/%s?ct=%s&len=%d", key, ct, size), nil
}

func (o *mediaObjects) CopyObject(_ context.Context, src, dst string) error {
	o.mu.Lock()
	if o.onCopy != nil {
		o.onCopy(src, o.objects)
	}
	info, ok := o.objects[src]
	if !ok {
		o.mu.Unlock()
		return fmt.Errorf("copy: %w", storage.ErrObjectNotFound)
	}
	o.objects[dst] = info
	o.mu.Unlock()
	if o.afterCopy != nil { // runs without the lock: a test can park a worker here
		o.afterCopy(src, dst)
	}
	return nil
}
func (o *mediaObjects) GeneratePresignedDownloadURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://s3.test/get/" + key, nil
}
func (o *mediaObjects) HeadObject(_ context.Context, key string) (storage.ObjectInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if info, ok := o.objects[key]; ok {
		return info, nil
	}
	return storage.ObjectInfo{}, fmt.Errorf("head: %w", storage.ErrObjectNotFound)
}
func (o *mediaObjects) DeleteObject(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failDelete[key] {
		return errors.New("s3 unavailable")
	}
	delete(o.objects, key)
	o.deleted = append(o.deleted, key)
	return nil
}

type mediaEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	repo    *repository.PostgresRepository
	wallet  *mediaWallet
	objects *mediaObjects
	m       *MediaOrders
	tenant  string
	user    string
}

func newMediaEnv(t *testing.T, balance int64) *mediaEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M3_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set LIVENTO_M3_TEST_DATABASE_URL for the media orders Postgres suite")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := repository.NewPostgresRepository(pool)
	repo.WithMediaNotifier(notification.NewOutboxNotifier(repo, false))
	e := &mediaEnv{t: t, pool: pool, repo: repo, wallet: newMediaWallet(balance), objects: &mediaObjects{objects: map[string]storage.ObjectInfo{}},
		tenant: uuid.NewString(), user: uuid.NewString()}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, e.user, e.user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.user)
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, e.tenant, e.user)
	e.m = NewMediaOrders(repo, e.objects, e.wallet, MediaOrdersConfig{Enabled: true}, nil)
	return e
}

func (e *mediaEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *mediaEnv) count(sql string, args ...any) (n int) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// upload presigns a file and "uploads" it by registering its object with the fake storage.
func (e *mediaEnv) upload(size int64, contentType string) string {
	e.t.Helper()
	tk, err := e.m.PresignInput(context.Background(), e.tenant, e.user, "a.jpg", contentType, size)
	if err != nil {
		e.t.Fatal(err)
	}
	e.put(tk.FileID, size, contentType)
	return tk.FileID
}

func (e *mediaEnv) put(fileID string, size int64, contentType string) {
	var key string
	if err := e.pool.QueryRow(context.Background(), `SELECT object_key FROM media_order_files WHERE id=$1`, fileID).Scan(&key); err != nil {
		e.t.Fatal(err)
	}
	e.objects.mu.Lock()
	e.objects.objects[key] = storage.ObjectInfo{Size: size, ContentType: contentType}
	e.objects.mu.Unlock()
}

func photoForm() json.RawMessage {
	return json.RawMessage(`{"product_name":"Áo thun","product_type":"fashion","purpose":"shopee","aspect_ratio":"1:1","must_keep_notes":"giữ logo"}`)
}

func (e *mediaEnv) submit(key string, qty int, ids ...string) (*domain.MediaOrder, bool, error) {
	return e.m.SubmitOrder(context.Background(), e.tenant, e.user, key, SubmitInput{OrderType: "photo", Quantity: qty, Form: photoForm(), FileIDs: ids})
}

func (e *mediaEnv) newOrder(qty int) *domain.MediaOrder {
	e.t.Helper()
	o, _, err := e.submit("key-"+uuid.NewString(), qty, e.upload(1000, "image/jpeg"))
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

func (e *mediaEnv) deliver(o *domain.MediaOrder, op string) {
	e.t.Helper()
	ctx := context.Background()
	tk, err := e.m.ResultUpload(ctx, o.ID, op, "r.png", "image/png", 5000)
	if err != nil {
		e.t.Fatal(err)
	}
	e.put(tk.FileID, 5000, "image/png")
	if _, err = e.m.AttachResults(ctx, o.ID, op, []string{tk.FileID}); err != nil {
		e.t.Fatal(err)
	}
	if _, err = e.m.Deliver(ctx, o.ID, op, "xong"); err != nil {
		e.t.Fatal(err)
	}
}

func TestMediaSubmitChargesOnceAndIsIdempotent(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(2000, "image/jpeg")
	o, replayed, err := e.submit("idem-key-1", 3, f)
	if err != nil || replayed || o.Status != "new" || o.UnitsCharged != 3 {
		t.Fatalf("submit: %+v replayed=%v err=%v", o, replayed, err)
	}
	if e.wallet.Balance() != 97 {
		t.Fatalf("balance %d (3 photos charge 3 photo units)", e.wallet.Balance())
	}
	again, replayed, err := e.submit("idem-key-1", 3, f)
	if err != nil || !replayed || again.ID != o.ID || e.wallet.Balance() != 97 {
		t.Fatalf("replay: %+v %v %v balance=%d", again, replayed, err, e.wallet.Balance())
	}
	if _, _, err = e.submit("idem-key-1", 4, f); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("changed content under the same key must conflict, got %v", err)
	}
	if n := e.count(`SELECT count(*) FROM email_outbox WHERE template='media_order_received' AND tenant_id=$1`, e.tenant); n != 1 {
		t.Fatalf("received emails: %d", n)
	}
	var stored map[string]any
	_ = json.Unmarshal(o.Form, &stored)
	if stored["aspect_ratio"] != "1:1" || stored["purpose"] != "shopee" {
		t.Fatalf("form not stored normalized: %v", stored)
	}
}

func TestMediaSubmitShortBalanceNamesTheKindAndLeavesNoOrder(t *testing.T) {
	e := newMediaEnv(t, 2) // 2 photo units, no video units
	_, _, err := e.submit("idem-key-2", 3, e.upload(100, "image/png"))
	var short *domain.InsufficientUnitsError
	if !errors.Is(err, domain.ErrUnitsInsufficient) || !errors.As(err, &short) || short.Kind != "photo" {
		t.Fatalf("3 photos with 2 photo units: want the photo kind to be short, got %v", err)
	}
	if n := e.count(`SELECT count(*) FROM media_orders WHERE tenant_id=$1`, e.tenant); n != 0 || e.wallet.Balance() != 2 {
		t.Fatalf("orders=%d balance=%d", n, e.wallet.Balance())
	}
}

func TestMediaSubmitRejectsBadUploadsBeforeCharging(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(100, "image/png")
	// The object is bigger than the limit: the presign step only knew the declared size.
	e.put(f, domain.MaxInputBytes+1, "image/png")
	if _, _, err := e.submit("idem-key-3", 1, f); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("oversize: %v", err)
	}
	g := e.upload(100, "image/png")
	e.put(g, 100, "image/gif")
	if _, _, err := e.submit("idem-key-3", 1, g); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("wrong type: %v", err)
	}
	missing, err := e.m.PresignInput(context.Background(), e.tenant, e.user, "m.png", "image/png", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = e.submit("idem-key-3", 1, missing.FileID); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("never uploaded: %v", err)
	}
	if e.wallet.Balance() != 100 || e.wallet.consumeHits != 0 {
		t.Fatal("nothing may be charged for an invalid upload")
	}
	if _, err = e.m.PresignInput(context.Background(), e.tenant, e.user, "x.gif", "image/gif", 10); err == nil {
		t.Fatal("gif must not be presigned")
	}
	if _, err = e.m.PresignInput(context.Background(), e.tenant, e.user, "x.png", "image/png", domain.MaxInputBytes+1); err == nil {
		t.Fatal("over 10 MB must not be presigned")
	}
	if _, _, err = e.submit("idem-key-4", 1); err == nil {
		t.Fatal("an order needs at least one photo")
	}
}

type mediaFailingInsert struct{ MediaOrderStore }

func (mediaFailingInsert) InsertMediaOrder(context.Context, *domain.MediaOrder, int, map[string]domain.MediaFileProof) error {
	return errors.New("database unavailable")
}

func TestMediaInsertFailureAfterChargeRefunds(t *testing.T) {
	e := newMediaEnv(t, 50)
	e.m.store = mediaFailingInsert{e.repo}
	if _, _, err := e.submit("idem-key-5", 2, e.upload(10, "image/webp")); err == nil {
		t.Fatal("expected the insert failure")
	}
	if e.wallet.Balance() != 50 || len(e.wallet.refunded) != 1 {
		t.Fatalf("charge must be refunded: balance=%d refunds=%v", e.wallet.Balance(), e.wallet.refunded)
	}
}

func TestMediaConcurrentDoubleSubmitCreatesOneOrder(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(10, "image/jpeg")
	var wg sync.WaitGroup
	var created, replays, failures atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, replayed, err := e.submit("idem-key-6", 1, f)
			switch {
			case err != nil:
				failures.Add(1)
			case replayed:
				replays.Add(1)
			default:
				created.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := e.count(`SELECT count(*) FROM media_orders WHERE tenant_id=$1`, e.tenant); n != 1 || e.wallet.Balance() != 99 {
		t.Fatalf("orders=%d balance=%d created=%d replays=%d failures=%d", n, e.wallet.Balance(), created.Load(), replays.Load(), failures.Load())
	}
	if failures.Load() != 0 || created.Load() != 1 {
		t.Fatalf("created=%d replays=%d failures=%d", created.Load(), replays.Load(), failures.Load())
	}
}

func TestMediaTwoOperatorsClaimOnlyOneWins(t *testing.T) {
	e := newMediaEnv(t, 100)
	o := e.newOrder(1)
	ops := []string{uuid.NewString(), uuid.NewString()}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range ops {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = e.m.Claim(context.Background(), o.ID, ops[i])
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, domain.ErrAlreadyClaimed) {
			t.Fatalf("loser must get ErrAlreadyClaimed, got %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("wins=%d", wins)
	}
	cur, _ := e.m.TeamGet(context.Background(), o.ID)
	if _, err := e.m.Claim(context.Background(), o.ID, *cur.Assignee); err != nil {
		t.Fatalf("the owner repeating the claim is a replay: %v", err)
	}
}

func TestMediaLifecycleNeedsInfoDeliverFixAndRedo(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(2)
	if _, err := e.m.NeedsInfo(ctx, o.ID, op, "hỏi"); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("needs_info before pickup: %v", err)
	}
	if _, err := e.m.Claim(ctx, o.ID, op); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Cancel(ctx, e.tenant, e.user, o.ID); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("cancel after pickup: %v", err)
	}
	if _, err := e.m.NeedsInfo(ctx, o.ID, op, "  "); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("empty question: %v", err)
	}
	if _, err := e.m.NeedsInfo(ctx, o.ID, op, "Logo màu gì?"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM email_outbox WHERE template='media_order_needs_info' AND tenant_id=$1`, e.tenant); n != 1 {
		t.Fatalf("needs_info emails: %d", n)
	}
	if _, err := e.m.Reply(ctx, e.tenant, e.user, o.ID, "Màu xanh", []string{e.upload(10, "image/png")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Deliver(ctx, o.ID, op, ""); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("deliver without results: %v", err)
	}
	cur, _ := e.m.TeamGet(ctx, o.ID)
	if cur.Status != "in_progress" {
		t.Fatalf("a refused delivery must not change the status: %s", cur.Status)
	}
	// Results are not downloadable by the customer before delivery.
	tk, _ := e.m.ResultUpload(ctx, o.ID, op, "r.mp4", "video/mp4", 10)
	if tk != nil {
		t.Fatal("a photo order must not accept an mp4 result")
	}
	e.deliver(o, op)
	d, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	var resultID string
	for _, f := range d.Files {
		if f.Role == "result" {
			resultID = f.ID
		}
	}
	if d.Status != "delivered" || d.DeliveredAt == nil || d.PurgeAfter == nil || resultID == "" {
		t.Fatalf("delivered order: %+v", d)
	}
	if l, err := e.m.Download(ctx, e.tenant, o.ID, resultID); err != nil || l.URL == "" {
		t.Fatalf("download: %v", err)
	}
	if _, err := e.m.Download(ctx, uuid.NewString(), o.ID, resultID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("another tenant must not download: %v", err)
	}
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "bogus", "", nil); err == nil {
		t.Fatal("reason must come from the fixed list")
	}
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "text_logo_wrong", "sai logo", []string{resultID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "image_defect", "", nil); !errors.Is(err, domain.ErrFixAlreadyRequested) {
		t.Fatalf("second fix: %v", err)
	}
	if _, err := e.m.DecideFix(ctx, o.ID, op, false, ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("a rejection needs a reason: %v", err)
	}
	if _, err := e.m.DecideFix(ctx, o.ID, op, true, ""); err != nil {
		t.Fatal(err)
	}
	cur, _ = e.m.TeamGet(ctx, o.ID)
	if cur.Status != "redo_in_progress" || cur.FixRequest.Status != "accepted" || e.wallet.Balance() != 98 {
		t.Fatalf("redo: %s fix=%+v balance=%d (a redo is free)", cur.Status, cur.FixRequest, e.wallet.Balance())
	}
	e.deliver(o, op)
	if _, err := e.m.DecideFix(ctx, o.ID, op, true, ""); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("a decided fix cannot be decided again: %v", err)
	}
}

func TestMediaFixRejectedKeepsDeliveredAndStoresReason(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "file_broken", "", nil); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("fix before delivery: %v", err)
	}
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "file_broken", "", []string{uuid.NewString()}); !errors.Is(err, domain.ErrFileInvalid) {
		t.Fatalf("marked file must be a result of this order: %v", err)
	}
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "not_per_form", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.DecideFix(ctx, o.ID, op, false, "Đúng theo form"); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	if cur.Status != "delivered" || cur.FixRequest.Status != "rejected" || *cur.FixRequest.DecisionReason != "Đúng theo form" {
		t.Fatalf("%s %+v", cur.Status, cur.FixRequest)
	}
	if n := e.count(`SELECT count(*) FROM email_outbox WHERE template='media_order_fix_decided' AND tenant_id=$1`, e.tenant); n != 1 {
		t.Fatalf("decision emails: %d", n)
	}
}

func TestMediaFixWindowCloses(t *testing.T) {
	e := newMediaEnv(t, 100)
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(context.Background(), o.ID, op)
	e.deliver(o, op)
	e.exec(`UPDATE media_orders SET delivered_at = now() - interval '8 days' WHERE id=$1`, o.ID)
	if _, err := e.m.RequestFix(context.Background(), e.tenant, e.user, o.ID, "file_broken", "", nil); !errors.Is(err, domain.ErrFixWindowClosed) {
		t.Fatalf("after 7 days: %v", err)
	}
}

func TestMediaCancelRefundsAndIsRepeatable(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o := e.newOrder(4)
	if e.wallet.Balance() != 96 {
		t.Fatal("charge")
	}
	c, err := e.m.Cancel(ctx, e.tenant, e.user, o.ID)
	if err != nil || c.Status != "cancelled" || c.RefundState == nil || *c.RefundState != "done" || e.wallet.Balance() != 100 {
		t.Fatalf("cancel: %+v %v balance=%d", c, err, e.wallet.Balance())
	}
	if _, err = e.m.Cancel(ctx, e.tenant, e.user, o.ID); err != nil || e.wallet.Balance() != 100 {
		t.Fatalf("repeat: %v balance=%d", err, e.wallet.Balance())
	}
	if _, err = e.m.Cancel(ctx, uuid.NewString(), e.user, o.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("another tenant: %v", err)
	}
}

func TestMediaPendingRefundIsRetriedBySweeper(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o := e.newOrder(1)
	e.wallet.failRefunds = 1
	c, err := e.m.Cancel(ctx, e.tenant, e.user, o.ID)
	if err != nil || *c.RefundState != "pending" || e.wallet.Balance() != 99 {
		t.Fatalf("pending: %+v %v", c, err)
	}
	e.exec(`UPDATE media_orders SET updated_at = now() - interval '5 minutes' WHERE id=$1`, o.ID)
	refunds, _, err := e.m.Sweep(ctx)
	if err != nil || refunds < 1 || e.wallet.Balance() != 100 {
		t.Fatalf("sweep: refunds=%d err=%v balance=%d", refunds, err, e.wallet.Balance())
	}
	if e.count(`SELECT count(*) FROM media_orders WHERE id=$1 AND refund_state='done'`, o.ID) != 1 {
		t.Fatal("refund_state must be done")
	}
}

func TestMediaTeamRefundNeedsReasonAndIsIdempotent(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	if _, err := e.m.Refund(ctx, o.ID, op, " "); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("reason required: %v", err)
	}
	for i := 0; i < 2; i++ {
		r, err := e.m.Refund(ctx, o.ID, op, "Không làm được")
		if err != nil || r.Status != "refunded" || e.wallet.Balance() != 100 {
			t.Fatalf("refund %d: %+v %v balance=%d", i, r, err, e.wallet.Balance())
		}
	}
	if _, err := e.m.Claim(ctx, o.ID, uuid.NewString()); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("refunded order cannot be claimed: %v", err)
	}
}

func TestMediaSweeperDeletesExpiredAndOrphanFiles(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	orphan, _ := e.m.PresignInput(ctx, e.tenant, e.user, "o.png", "image/png", 10)
	e.put(orphan.FileID, 10, "image/png")
	if _, files, err := e.m.Sweep(ctx); err != nil || files != 0 {
		t.Fatalf("nothing is due yet: files=%d err=%v", files, err)
	}
	e.exec(`UPDATE media_orders SET purge_after = now() - interval '1 minute' WHERE id=$1`, o.ID)
	e.exec(`UPDATE media_order_files SET created_at = now() - interval '2 days' WHERE id=$1`, orphan.FileID)
	_, files, err := e.m.Sweep(ctx)
	if err != nil || files != 3 { // 1 input + 1 result + 1 orphan
		t.Fatalf("sweep: files=%d err=%v", files, err)
	}
	if e.count(`SELECT count(*) FROM media_orders WHERE id=$1 AND files_purged_at IS NOT NULL`, o.ID) != 1 {
		t.Fatal("order must be stamped purged")
	}
	d, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	if _, err = e.m.Download(ctx, e.tenant, o.ID, d.Files[0].ID); !errors.Is(err, domain.ErrFileExpired) {
		t.Fatalf("download after purge: %v", err)
	}
	if _, files, _ = e.m.Sweep(ctx); files != 0 {
		t.Fatal("a second pass has nothing left")
	}
}

func TestMediaTeamListFiltersAndPaginates(t *testing.T) {
	e := newMediaEnv(t, 1000)
	ctx := context.Background()
	op := uuid.NewString()
	for i := 0; i < 3; i++ {
		e.newOrder(1)
	}
	first := e.newOrder(1)
	_, _ = e.m.Claim(ctx, first.ID, op)
	rows, more, err := e.m.TeamList(ctx, domain.MediaOrderFilter{TenantID: e.tenant, Statuses: []string{"new"}, Limit: 2})
	if err != nil || len(rows) != 2 || !more {
		t.Fatalf("page: %d more=%v %v", len(rows), more, err)
	}
	rows, more, _ = e.m.TeamList(ctx, domain.MediaOrderFilter{TenantID: e.tenant, Statuses: []string{"new"}, Limit: 2, Offset: 2})
	if len(rows) != 1 || more {
		t.Fatalf("last page: %d more=%v", len(rows), more)
	}
	rows, _, _ = e.m.TeamList(ctx, domain.MediaOrderFilter{TenantID: e.tenant, Assignee: op, Limit: 10})
	if len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("assignee filter: %d", len(rows))
	}
	rows, _, _ = e.m.TeamList(ctx, domain.MediaOrderFilter{TenantID: e.tenant, Assignee: "unassigned", OrderType: "video", Limit: 10})
	if len(rows) != 0 {
		t.Fatalf("type filter: %d", len(rows))
	}
	mine, _, _ := e.m.ListMine(ctx, e.tenant, nil, 10, 0)
	if len(mine) != 4 {
		t.Fatalf("customer list: %d", len(mine))
	}
	other, _, _ := e.m.ListMine(ctx, uuid.NewString(), nil, 10, 0)
	if len(other) != 0 {
		t.Fatal("another tenant sees nothing")
	}
}

// A tenant-scoped, non-owner login sees only its own tenant's rows (RLS), and the team scope sees all.
func TestMediaRowLevelSecurityIsolatesTenants(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o := e.newOrder(1)
	e.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='media_rls_probe') THEN CREATE ROLE media_rls_probe NOLOGIN; END IF; END $$`)
	e.exec(`GRANT SELECT ON media_orders TO media_rls_probe`)
	visible := func(tenant, scope string) int {
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SET LOCAL ROLE media_rls_probe`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true),set_config('app.media_orders_scope',$2,true)`, tenant, scope); err != nil {
			t.Fatal(err)
		}
		var n int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM media_orders WHERE id=$1`, o.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if visible(e.tenant, "") != 1 || visible(uuid.NewString(), "") != 0 || visible("", "") != 0 || visible("", "team") != 1 {
		t.Fatal("tenant isolation by RLS is broken")
	}
}

func TestMediaEventsAreAppendOnly(t *testing.T) {
	e := newMediaEnv(t, 100)
	o := e.newOrder(1)
	if _, err := e.pool.Exec(context.Background(), `UPDATE media_order_events SET event_type='x' WHERE order_id=$1`, o.ID); err == nil {
		t.Fatal("events must be append-only")
	}
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM media_order_events WHERE order_id=$1`, o.ID); err == nil {
		t.Fatal("events must be append-only")
	}
}

// Photo and video units are separate: a video order never spends photo units (and the answer says VIDEO was short), a
// photo order never spends video units, a video order charges one video unit per video, and cancelling restores the same kind.
func TestMediaOrdersChargeAndRefundTheirOwnKindOnly(t *testing.T) {
	e := newMediaEnv(t, 50)
	e.wallet.setBalance("video", 2)
	ctx := context.Background()
	video := func(key string, qty int) (*domain.MediaOrder, bool, error) {
		return e.m.SubmitOrder(ctx, e.tenant, e.user, key, SubmitInput{OrderType: "video", Quantity: qty, FileIDs: []string{e.upload(1000, "image/jpeg")},
			Form: json.RawMessage(`{"product_name":"Ao","key_message":"giam gia"}`)})
	}
	_, _, err := video("video-key-1", 3)
	var short *domain.InsufficientUnitsError
	if !errors.As(err, &short) || short.Kind != "video" {
		t.Fatalf("3 videos with 2 video units (and 50 photo units) must be refused naming video: %v", err)
	}
	if e.wallet.BalanceOf("photo") != 50 || e.wallet.BalanceOf("video") != 2 {
		t.Fatal("a refused order changes no balance")
	}
	o, _, err := video("video-key-2", 2)
	if err != nil || o.UnitsCharged != 2 || o.OrderType != "video" {
		t.Fatalf("2 videos charge 2 video units: %+v %v", o, err)
	}
	if e.wallet.BalanceOf("photo") != 50 || e.wallet.BalanceOf("video") != 0 {
		t.Fatalf("video order spends only video units: photo=%d video=%d", e.wallet.BalanceOf("photo"), e.wallet.BalanceOf("video"))
	}
	if _, err := e.m.Cancel(ctx, e.tenant, e.user, o.ID); err != nil {
		t.Fatal(err)
	}
	if e.wallet.BalanceOf("photo") != 50 || e.wallet.BalanceOf("video") != 2 {
		t.Fatalf("cancel restores the same kind: photo=%d video=%d", e.wallet.BalanceOf("photo"), e.wallet.BalanceOf("video"))
	}
	if _, _, err := e.submit("photo-key-1", 4, e.upload(1000, "image/jpeg")); err != nil || e.wallet.BalanceOf("photo") != 46 || e.wallet.BalanceOf("video") != 2 {
		t.Fatalf("a photo order spends only photo units: %v photo=%d video=%d", err, e.wallet.BalanceOf("photo"), e.wallet.BalanceOf("video"))
	}
}
