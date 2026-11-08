package usecase

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/storage"
)

// Round 2: barrier-based tests of the order lock shared by submit, compensation and the sweeper.

func (e *mediaEnv) openIntent(key string) (*domain.MediaOrder, domain.MediaIntent) {
	e.t.Helper()
	ctx := context.Background()
	o := &domain.MediaOrder{ID: orderIDFor(e.tenant, key), TenantID: e.tenant, CreatedBy: e.user, OrderType: "photo", Quantity: 1,
		CreditAmount: 5, IdempotencyKey: key, RequestHash: "h", Form: []byte(`{}`)}
	attempt, err := e.repo.BeginMediaIntent(ctx, o, "customer:"+e.user)
	if err != nil {
		e.t.Fatal(err)
	}
	o.ConsumeKey = domain.MediaConsumeKey(o.ID, attempt)
	if err = e.wallet.ConsumeWallet(ctx, e.tenant, 5, o.ConsumeKey, "customer:x", "r"); err != nil {
		e.t.Fatal(err)
	}
	_, _ = e.repo.SetMediaIntentState(ctx, e.tenant, o.ID, attempt, domain.IntentConsumed)
	return o, domain.MediaIntent{OrderID: o.ID, Attempt: attempt, TenantID: e.tenant, ConsumeKey: o.ConsumeKey, Amount: 5}
}

func (e *mediaEnv) refundFn() func(context.Context) error {
	return func(ctx context.Context) error {
		return e.wallet.RefundWallet(ctx, e.tenant, "", 0, "", "", "")
	}
}

// The sweeper found no order and is about to refund; a submit tries to commit the same attempt. The insert must wait for
// the lock, find the attempt closed and fail: no live order is ever refunded, no refunded attempt ever commits.
func TestMediaSettlementAndOrderInsertAreSerializedOnTheSameLock(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o, intent := e.openIntent("lock-key-1")
	inRefund, release := make(chan struct{}), make(chan struct{})
	var outcome string
	var serr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		outcome, serr = e.repo.SettleMediaIntent(ctx, intent, func(c context.Context) error {
			close(inRefund) // the order lookup already found nothing
			<-release
			return e.wallet.RefundWallet(c, e.tenant, intent.ConsumeKey, 5, domain.MediaRefundKey(intent.ConsumeKey), "system", "x")
		})
	}()
	<-inRefund
	var insertErr error
	go func() {
		defer wg.Done()
		insertErr = e.repo.InsertMediaOrder(ctx, o, intent.Attempt, map[string]domain.MediaFileProof{})
	}()
	e.waitForLockWaiter() // the insert is parked behind the sweeper
	close(release)
	wg.Wait()
	if serr != nil || outcome != repository.SettledRefunded {
		t.Fatalf("settle: %q %v", outcome, serr)
	}
	if !errors.Is(insertErr, domain.ErrStateConflict) || e.count(`SELECT count(*) FROM media_orders WHERE id=$1`, o.ID) != 0 {
		t.Fatalf("a late insert of a closed attempt must not commit: %v", insertErr)
	}
	if e.wallet.Balance() != 100 || e.intentStates(o.ID) != "refunded" {
		t.Fatalf("balance=%d intents=%s", e.wallet.Balance(), e.intentStates(o.ID))
	}
}

func TestMediaSettlementNeverRefundsALiveOrder(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o, intent := e.openIntent("lock-key-2")
	if err := e.repo.InsertMediaOrder(ctx, o, intent.Attempt, map[string]domain.MediaFileProof{}); err != nil {
		t.Fatal(err)
	}
	// Even a settlement that arrives with a stale view (the intent row is forced back open) finds the order and refunds nothing.
	e.exec(`UPDATE media_order_intents SET state='consumed' WHERE order_id=$1`, o.ID)
	called := false
	outcome, err := e.repo.SettleMediaIntent(ctx, intent, func(context.Context) error { called = true; return nil })
	if err != nil || outcome != repository.SettledCompleted || called || e.wallet.Balance() != 95 {
		t.Fatalf("outcome=%q err=%v refunded=%v balance=%d", outcome, err, called, e.wallet.Balance())
	}
	// A second settlement of the now closed attempt does nothing.
	if outcome, _ = e.repo.SettleMediaIntent(ctx, intent, func(context.Context) error { called = true; return nil }); outcome != repository.SettledClosed || called {
		t.Fatalf("closed attempt: %q %v", outcome, called)
	}
}

type intentHooks struct {
	MediaOrderStore
	beforeOpen   func()
	beforeInsert func()
}

func (h *intentHooks) MediaIntentOpen(ctx context.Context, tenant, orderID string, attempt int) (bool, error) {
	if h.beforeOpen != nil {
		f := h.beforeOpen
		h.beforeOpen = nil
		f()
	}
	return h.MediaOrderStore.MediaIntentOpen(ctx, tenant, orderID, attempt)
}

func (h *intentHooks) InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, attempt int, p map[string]domain.MediaFileProof) error {
	if h.beforeInsert != nil {
		f := h.beforeInsert
		h.beforeInsert = nil
		f()
	}
	return h.MediaOrderStore.InsertMediaOrder(ctx, o, attempt, p)
}

type walletHooks struct {
	*mediaWallet
	afterConsume func()
}

func (w *walletHooks) ConsumeWallet(ctx context.Context, tenant string, amount int64, key, actor, reason string) error {
	err := w.mediaWallet.ConsumeWallet(ctx, tenant, amount, key, actor, reason)
	if err == nil && w.afterConsume != nil {
		f := w.afterConsume
		w.afterConsume = nil
		f()
	}
	return err
}

// ageAndSweep makes every open attempt of the order stale and runs the sweeper, like a sweeper that got there first.
func (e *mediaEnv) ageAndSweep(orderID string) {
	e.t.Helper()
	e.exec(`UPDATE media_order_intents SET updated_at = now() - interval '1 hour' WHERE order_id=$1 AND state IN ('pending','consumed')`, orderID)
	if _, _, err := e.m.Sweep(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func TestMediaLateWorkerAfterSweeperClosureOpensANewAttemptAndChargesOnce(t *testing.T) {
	id := func(key string, e *mediaEnv) string { return orderIDFor(e.tenant, key) }
	check := func(t *testing.T, e *mediaEnv, key string, wantIntents string) {
		t.Helper()
		o, err := e.repo.FindMediaOrderByKey(context.Background(), e.tenant, key)
		if err != nil {
			t.Fatalf("the submit must still end with an order: %v", err)
		}
		if !strings.HasSuffix(o.ConsumeKey, ":2") || e.wallet.Balance() != 95 || e.intentStates(id(key, e)) != wantIntents {
			t.Fatalf("key=%s balance=%d intents=%s", o.ConsumeKey, e.wallet.Balance(), e.intentStates(id(key, e)))
		}
	}
	t.Run("closed before the wallet is touched", func(t *testing.T) {
		e := newMediaEnv(t, 100)
		hooks := &intentHooks{MediaOrderStore: e.repo}
		hooks.beforeOpen = func() { e.ageAndSweep(id("late-key-1", e)) }
		e.m.store = hooks
		if _, _, err := e.submit("late-key-1", 1, e.upload(100, "image/png")); err != nil {
			t.Fatal(err)
		}
		check(t, e, "late-key-1", "refunded,completed")
		if len(e.wallet.consumed) != 1 {
			t.Fatalf("the closed attempt must never have consumed: %v", e.wallet.consumed)
		}
	})
	t.Run("closed while the wallet call ran", func(t *testing.T) {
		e := newMediaEnv(t, 100)
		e.m.wallet = &walletHooks{mediaWallet: e.wallet, afterConsume: func() { e.ageAndSweep(id("late-key-2", e)) }}
		if _, _, err := e.submit("late-key-2", 1, e.upload(100, "image/png")); err != nil {
			t.Fatal(err)
		}
		check(t, e, "late-key-2", "refunded,completed")
		if len(e.wallet.consumed) != 2 || len(e.wallet.refunded) != 1 {
			t.Fatalf("consumed=%v refunded=%v", e.wallet.consumed, e.wallet.refunded)
		}
	})
	t.Run("closed before the order insert", func(t *testing.T) {
		e := newMediaEnv(t, 100)
		hooks := &intentHooks{MediaOrderStore: e.repo}
		hooks.beforeInsert = func() { e.ageAndSweep(id("late-key-3", e)) }
		e.m.store = hooks
		if _, _, err := e.submit("late-key-3", 1, e.upload(100, "image/png")); err != nil {
			t.Fatal(err)
		}
		check(t, e, "late-key-3", "refunded,completed")
	})
}

// Two twins seal the same upload while its bytes change: each writes its own destination, exactly one is attached, the
// stored ETag is the winner's, and the loser deletes only the copy it made.
func TestMediaConcurrentSealsNeverOverwriteTheAcceptedObject(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	f := e.upload(100, "image/jpeg")
	var upload string
	_ = e.pool.QueryRow(ctx, `SELECT object_key FROM media_order_files WHERE id=$1`, f).Scan(&upload)
	e.objects.objects[upload] = storage.ObjectInfo{Size: 100, ContentType: "image/jpeg", ETag: "e1"}
	var copies atomic.Int32
	aCopied, bSealed := make(chan struct{}), make(chan struct{})
	var aDst string
	e.objects.afterCopy = func(src, dst string) {
		if copies.Add(1) == 1 { // twin A: parked between its copy and its attach
			aDst = dst
			close(aCopied)
			<-bSealed
		}
	}
	type result struct {
		o        *domain.MediaOrder
		replayed bool
		err      error
	}
	aDone := make(chan result, 1)
	go func() {
		o, replayed, err := e.submit("twin-key-1", 1, f)
		aDone <- result{o, replayed, err}
	}()
	<-aCopied
	e.objects.mu.Lock()
	e.objects.objects[upload] = storage.ObjectInfo{Size: 200, ContentType: "image/jpeg", ETag: "e2"} // the bytes changed
	e.objects.mu.Unlock()
	b, _, err := e.submit("twin-key-1", 1, f)
	if err != nil {
		t.Fatal(err)
	}
	close(bSealed)
	a := <-aDone
	if a.err != nil || !a.replayed || a.o.ID != b.ID {
		t.Fatalf("twin A must end as a replay of B's order: %+v", a)
	}
	var stored, etag string
	_ = e.pool.QueryRow(ctx, `SELECT object_key, COALESCE(etag,'') FROM media_order_files WHERE id=$1`, f).Scan(&stored, &etag)
	if stored == aDst || etag != "e2" || e.objects.objects[stored].ETag != "e2" || e.objects.objects[stored].Size != 200 {
		t.Fatalf("the stored object must be the winner's: key=%s etag=%s obj=%+v", stored, etag, e.objects.objects[stored])
	}
	if _, left := e.objects.objects[aDst]; left {
		t.Fatal("the loser must delete the copy it created")
	}
	finals := 0
	for k := range e.objects.objects {
		if strings.Contains(k, "/final/") {
			finals++
		}
	}
	if finals != 1 || e.count(`SELECT count(*) FROM media_orders WHERE tenant_id=$1`, e.tenant) != 1 || e.wallet.Balance() != 95 {
		t.Fatalf("finals=%d balance=%d", finals, e.wallet.Balance())
	}
}

func TestMediaKeysSeparatePendingFromFinalAndDeletesAreGuarded(t *testing.T) {
	objects := &mediaObjects{objects: map[string]storage.ObjectInfo{}}
	store := &keyStore{}
	m := NewMediaOrders(store, objects, nil, MediaOrdersConfig{Enabled: true}, nil)
	tenant, order := uuid.NewString(), uuid.NewString()
	ticket, err := m.PresignInput(context.Background(), tenant, "u", "a.jpg", "image/jpeg", 10)
	if err != nil || len(store.files) != 1 {
		t.Fatal(err)
	}
	pending := store.files[0]
	if !strings.HasPrefix(pending.ObjectKey, "media-orders/pending/"+tenant+"/uploads/") || ticket.FileID != pending.ID {
		t.Fatalf("pending key: %s", pending.ObjectKey)
	}
	objects.objects[pending.ObjectKey] = storage.ObjectInfo{Size: 10, ContentType: "image/jpeg"}
	one, _, err := m.seal(context.Background(), tenant, order, "in", []domain.MediaOrderFile{pending}, domain.InputContentTypes, domain.MaxInputBytes)
	if err != nil {
		t.Fatal(err)
	}
	two, _, err := m.seal(context.Background(), tenant, order, "in", []domain.MediaOrderFile{pending}, domain.InputContentTypes, domain.MaxInputBytes)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "media-orders/final/" + tenant + "/" + order + "/in/" + pending.ID + "-"
	if !strings.HasPrefix(one[pending.ID].FinalKey, prefix) || one[pending.ID].FinalKey == two[pending.ID].FinalKey {
		t.Fatalf("final keys must live under final/ and be unique per seal: %s %s", one[pending.ID].FinalKey, two[pending.ID].FinalKey)
	}
	for _, key := range []string{"other/prefix/x.jpg", "media-orders/pending/" + uuid.NewString() + "/x.jpg", "media-orders/final/" + tenant + "/../x.jpg", "media-orders/x.jpg"} {
		if m.ownsKey(tenant, key) {
			t.Errorf("the delete guard must refuse %s", key)
		}
		objects.objects[key] = storage.ObjectInfo{Size: 1}
		m.deleteQuietly(tenant, []string{key})
		if _, still := objects.objects[key]; !still {
			t.Errorf("a refused key was deleted: %s", key)
		}
	}
	foreign := domain.MediaOrderFile{TenantID: tenant, OrderID: &order, ObjectKey: "media-orders/final/" + tenant + "/" + uuid.NewString() + "/in/x.jpg"}
	if m.ownsFileKey(foreign) {
		t.Error("a final key of another order must be refused for this row")
	}
}

type keyStore struct {
	MediaOrderStore
	files []domain.MediaOrderFile
}

func (k *keyStore) CreateMediaUploadFile(_ context.Context, f domain.MediaOrderFile) error {
	k.files = append(k.files, f)
	return nil
}

func (k *keyStore) ReferencedMediaKeys(context.Context, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

// 000108 marks a result delivered only if it was attached at or before the order's recorded delivery; a replacement
// attached during a redo is never marked, however often the migration runs.
func TestMediaMigration108BackfillNeverMarksARedoReplacementAsDelivered(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	op := uuid.NewString()
	o := e.newOrder(1)
	_, _ = e.m.Claim(ctx, o.ID, op)
	e.deliver(o, op)
	if _, err := e.m.RequestFix(ctx, e.tenant, e.user, o.ID, "image_defect", "", nil); err != nil {
		t.Fatal(err)
	}
	_, _ = e.m.DecideFix(ctx, o.ID, op, true, "")
	tk, _ := e.m.ResultUpload(ctx, o.ID, op, "redo.png", "image/png", 50)
	e.put(tk.FileID, 50, "image/png")
	if _, err := e.m.AttachResults(ctx, o.ID, op, []string{tk.FileID}); err != nil {
		t.Fatal(err)
	}
	// Return to the state before 000108: no markers at all.
	e.exec(`UPDATE media_order_files SET delivered_at=NULL WHERE order_id=$1 AND role='result'`, o.ID)
	raw, err := os.ReadFile("../../../../migrations/000108_media_orders_hardening.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err = e.pool.Exec(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
		delivered := e.count(`SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='result' AND delivered_at IS NOT NULL AND id<>$2`, o.ID, tk.FileID)
		replacement := e.count(`SELECT count(*) FROM media_order_files WHERE id=$1 AND delivered_at IS NOT NULL`, tk.FileID)
		if delivered != 1 || replacement != 0 {
			t.Fatalf("run %d: first result delivered=%d replacement delivered=%d", i+1, delivered, replacement)
		}
	}
	mine, _ := e.m.GetMine(ctx, e.tenant, o.ID)
	for _, f := range mine.Files {
		if f.ID == tk.FileID {
			t.Fatal("the replacement must stay hidden after the backfill")
		}
	}
	_ = time.Second
}
