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
		UnitsCharged: 1, IdempotencyKey: key, RequestHash: "h", Form: []byte(`{}`)}
	attempt, err := e.repo.BeginMediaIntent(ctx, o, "customer:"+e.user)
	if err != nil {
		e.t.Fatal(err)
	}
	o.ConsumeKey = domain.MediaConsumeKey(o.ID, attempt)
	if err = e.wallet.ConsumeWallet(ctx, "photo", e.tenant, 1, o.ConsumeKey, "customer:x", "r"); err != nil {
		e.t.Fatal(err)
	}
	_, _ = e.repo.SetMediaIntentState(ctx, e.tenant, o.ID, attempt, domain.IntentConsumed)
	return o, domain.MediaIntent{OrderID: o.ID, Attempt: attempt, TenantID: e.tenant, ConsumeKey: o.ConsumeKey, Amount: 1, Kind: "photo"}
}

func (e *mediaEnv) refundFn() func(context.Context) error {
	return func(ctx context.Context) error {
		return e.wallet.RefundWallet(ctx, "photo", e.tenant, "", 0, "", "", "")
	}
}

// While the sweeper's refund is in flight the attempt is already 'refunding' (committed, lock released): a late insert of that
// attempt fails at once and can never commit, and the refund itself holds no database lock.
func TestMediaAttemptIsNonConsumableOnceItsRefundHasStarted(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o, intent := e.openIntent("lock-key-1")
	var insertErr error
	var stateInFlight string
	outcome, serr := e.repo.SettleMediaIntent(ctx, intent, func(c context.Context) error {
		stateInFlight = e.intentStates(o.ID)
		insertErr = e.repo.InsertMediaOrder(ctx, o, intent.Attempt, map[string]domain.MediaFileProof{})
		return e.wallet.RefundWallet(c, "photo", e.tenant, intent.ConsumeKey, 1, domain.MediaRefundKey(intent.ConsumeKey), "system", "x")
	})
	if serr != nil || outcome != repository.SettledRefunded || stateInFlight != "refunding" {
		t.Fatalf("settle: %q %v inflight=%s", outcome, serr, stateInFlight)
	}
	if !errors.Is(insertErr, domain.ErrStateConflict) || e.count(`SELECT count(*) FROM media_orders WHERE id=$1`, o.ID) != 0 {
		t.Fatalf("a late insert of a refunding attempt must not commit: %v", insertErr)
	}
	if e.wallet.Balance() != 100 || e.intentStates(o.ID) != "refunded" {
		t.Fatalf("balance=%d intents=%s", e.wallet.Balance(), e.intentStates(o.ID))
	}
}

// The order commit holds the lock (uncommitted); a settlement that started meanwhile waits for it and then finds the order.
func TestMediaSettlementWaitsForACommittingOrderAndRefundsNothing(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o, intent := e.openIntent("lock-key-9")
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 108))`, o.ID); err != nil {
		t.Fatal(err)
	}
	var refunds atomic.Int32
	type res struct {
		outcome string
		err     error
	}
	done := make(chan res, 1)
	go func() {
		out, err := e.repo.SettleMediaIntent(ctx, intent, func(context.Context) error { refunds.Add(1); return nil })
		done <- res{out, err}
	}()
	e.waitForLockWaiter()
	if _, err = tx.Exec(ctx, `INSERT INTO media_orders(id,tenant_id,created_by,order_type,quantity,units_charged,form,idempotency_key,request_hash,consume_key)
		VALUES($1,$2,$3,'photo',1,1,'{}','lock-key-9','h',$4)`, o.ID, e.tenant, e.user, o.ConsumeKey); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE media_order_intents SET state='completed' WHERE order_id=$1`, o.ID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.outcome != repository.SettledClosed || refunds.Load() != 0 || e.wallet.Balance() != 99 {
		t.Fatalf("%+v refunds=%d balance=%d", r, refunds.Load(), e.wallet.Balance())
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
	if err != nil || outcome != repository.SettledCompleted || called || e.wallet.Balance() != 99 {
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

func (w *walletHooks) ConsumeWallet(ctx context.Context, kind, tenant string, amount int64, key, actor, reason string) error {
	err := w.mediaWallet.ConsumeWallet(ctx, kind, tenant, amount, key, actor, reason)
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
		if !strings.HasSuffix(o.ConsumeKey, ":2") || e.wallet.Balance() != 99 || e.intentStates(id(key, e)) != wantIntents {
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
	if finals != 1 || e.count(`SELECT count(*) FROM media_orders WHERE tenant_id=$1`, e.tenant) != 1 || e.wallet.Balance() != 99 {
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

// seqWallet runs a hook after the n-th successful consume.
type seqWallet struct {
	*mediaWallet
	mu    sync.Mutex
	calls int
	after func(n int)
}

func (w *seqWallet) ConsumeWallet(ctx context.Context, kind, tenant string, amount int64, key, actor, reason string) error {
	err := w.mediaWallet.ConsumeWallet(ctx, kind, tenant, amount, key, actor, reason)
	w.mu.Lock()
	w.calls++
	n := w.calls
	w.mu.Unlock()
	if err == nil && w.after != nil {
		w.after(n)
	}
	return err
}

// Twin requests with one key both consume (same wallet key). A commits the order before B marks its attempt: B must replay
// A's order and must NOT return the charge that now belongs to a live order.
func TestMediaTwinThatLosesTheRaceDoesNotRefundTheLiveOrder(t *testing.T) {
	e := newMediaEnv(t, 100)
	f := e.upload(100, "image/png")
	aConsumed, bConsumed, aCommitted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	e.m.wallet = &seqWallet{mediaWallet: e.wallet, after: func(n int) {
		switch n {
		case 1: // twin A: wait until B has consumed too, then go on and commit
			close(aConsumed)
			<-bConsumed
		case 2: // twin B: parked until A's order is committed
			close(bConsumed)
			<-aCommitted
		}
	}}
	type result struct {
		o        *domain.MediaOrder
		replayed bool
		err      error
	}
	aDone, bDone := make(chan result, 1), make(chan result, 1)
	go func() {
		o, r, err := e.submit("twin-key-2", 1, f)
		aDone <- result{o, r, err}
	}()
	<-aConsumed
	go func() {
		o, r, err := e.submit("twin-key-2", 1, f)
		bDone <- result{o, r, err}
	}()
	a := <-aDone
	close(aCommitted)
	b := <-bDone
	if a.err != nil || b.err != nil || a.replayed || !b.replayed || a.o.ID != b.o.ID {
		t.Fatalf("A=%+v B=%+v", a, b)
	}
	if len(e.wallet.refunded) != 0 || e.wallet.Balance() != 99 || len(e.wallet.consumed) != 1 || e.intentStates(a.o.ID) != "completed" {
		t.Fatalf("the live order must keep its charge: refunds=%v balance=%d intents=%s", e.wallet.refunded, e.wallet.Balance(), e.intentStates(a.o.ID))
	}
}

// lossyRefundWallet performs the refund remotely and then reports a failure, like a lost response or a timeout.
type lossyRefundWallet struct {
	*mediaWallet
	lose atomic.Int32
}

func (w *lossyRefundWallet) RefundWallet(ctx context.Context, kind, tenant, consumeKey string, amount int64, refundKey, actor, reason string) error {
	err := w.mediaWallet.RefundWallet(ctx, kind, tenant, consumeKey, amount, refundKey, actor, reason)
	if err == nil && w.lose.Add(-1) >= 0 {
		return errors.New("timeout waiting for the refund response")
	}
	return err
}

// cancelAfterRefund makes the settlement's final transaction fail: the refund succeeded remotely, then the database "dies".
type cancelAfterRefund struct{ MediaOrderStore }

func (c cancelAfterRefund) SettleMediaIntent(ctx context.Context, i domain.MediaIntent, refund func(context.Context) error) (string, error) {
	ctx2, cancel := context.WithCancel(ctx)
	defer cancel()
	return c.MediaOrderStore.SettleMediaIntent(ctx2, i, func(c context.Context) error {
		err := refund(c)
		cancel()
		return err
	})
}

func TestMediaAmbiguousRefundLeavesTheConsumptionUnusableAndTheSweeperFinishes(t *testing.T) {
	for _, mode := range []string{"lost response", "database failure after the refund"} {
		t.Run(mode, func(t *testing.T) {
			e := newMediaEnv(t, 100)
			ctx := context.Background()
			lossy := &lossyRefundWallet{mediaWallet: e.wallet}
			var store MediaOrderStore = &failOnce{MediaOrderStore: e.repo}
			if mode == "lost response" {
				lossy.lose.Store(1)
			} else {
				store = cancelAfterRefund{store}
			}
			e.m.wallet, e.m.store = lossy, store
			f := e.upload(100, "image/png")
			id := orderIDFor(e.tenant, "amb-key-1")
			if _, _, err := e.submit("amb-key-1", 2, f); err == nil {
				t.Fatal("the first attempt must fail")
			}
			if e.intentStates(id) != "refunding" || e.wallet.Balance() != 100 {
				t.Fatalf("the attempt must stay non-consumable: intents=%s balance=%d", e.intentStates(id), e.wallet.Balance())
			}
			// An immediate retry must NOT resume the refunded consumption: a new attempt charges again, once.
			o, _, err := e.submit("amb-key-1", 2, f)
			if err != nil {
				t.Fatal(err)
			}
			if o.ConsumeKey != "media-order:"+id+":2" || e.wallet.Balance() != 98 || len(e.wallet.consumed) != 2 {
				t.Fatalf("retry: key=%s balance=%d consumed=%v", o.ConsumeKey, e.wallet.Balance(), e.wallet.consumed)
			}
			e.m.store = e.repo // the database is back
			e.exec(`UPDATE media_order_intents SET updated_at = now() - interval '1 hour' WHERE order_id=$1 AND state='refunding'`, id)
			if refunds, _, err := e.m.Sweep(ctx); err != nil || refunds != 1 {
				t.Fatalf("the sweeper must finish the refund: %d %v", refunds, err)
			}
			if e.intentStates(id) != "refunded,completed" || e.wallet.Balance() != 98 {
				t.Fatalf("after the sweeper: intents=%s balance=%d (the refund is idempotent)", e.intentStates(id), e.wallet.Balance())
			}
		})
	}
}

// oneShotWallet runs a hook before (or after) the first consume.
type oneShotWallet struct {
	*mediaWallet
	before, after func()
	mu            sync.Mutex
	fired         bool
}

func (w *oneShotWallet) ConsumeWallet(ctx context.Context, kind, tenant string, amount int64, key, actor, reason string) error {
	w.mu.Lock()
	first := !w.fired
	w.fired = true
	w.mu.Unlock()
	if first && w.before != nil {
		w.before()
	}
	err := w.mediaWallet.ConsumeWallet(ctx, kind, tenant, amount, key, actor, reason)
	if first && err == nil && w.after != nil {
		w.after()
	}
	return err
}

func keysOf(m map[string]int64) string {
	var ks []string
	for k := range m {
		ks = append(ks, k[strings.LastIndex(k, ":"):])
	}
	return strings.Join(ks, ",")
}

// Worker A passed its open check and pauses before consuming; the sweeper closes attempt 1 (its refund finds nothing and
// leaves a fence); B opens attempt 2 and commits. A resumes: its consume is FENCED, so nothing extra is charged.
func TestMediaLateConsumeAfterTheSweeperClosedTheAttemptIsFenced(t *testing.T) {
	e := newMediaEnv(t, 100)
	const key = "fence-key-1"
	f := e.upload(100, "image/png")
	var bOrder *domain.MediaOrder
	e.m.wallet = &oneShotWallet{mediaWallet: e.wallet, before: func() {
		e.ageAndSweep(orderIDFor(e.tenant, key)) // sweeper: attempt 1 has no consumption -> refund "not found" -> fence
		b, _, err := e.submit(key, 1, f)         // B: attempt 2, consumes and commits
		if err != nil {
			t.Errorf("B: %v", err)
		}
		bOrder = b
	}}
	o, replayed, err := e.submit(key, 1, f)
	if err != nil || !replayed || bOrder == nil || o.ID != bOrder.ID {
		t.Fatalf("A must end as a replay of B's order: %v replayed=%v", err, replayed)
	}
	if !e.wallet.fenced[domain.MediaConsumeKey(o.ID, 1)] || keysOf(e.wallet.consumed) != ":2" || e.wallet.Balance() != 99 {
		t.Fatalf("exactly one charge, by attempt 2: fenced=%v consumed=%s balance=%d", e.wallet.fenced, keysOf(e.wallet.consumed), e.wallet.Balance())
	}
	if e.intentStates(o.ID) != "refunded,completed" {
		t.Fatalf("intents=%s", e.intentStates(o.ID))
	}
	// And the fence is durable: a consume of the closed key is rejected for everyone.
	if err := e.wallet.ConsumeWallet(context.Background(), "photo", e.tenant, 1, domain.MediaConsumeKey(o.ID, 1), "x", "x"); !errors.Is(err, domain.ErrUnitsFenced) {
		t.Fatalf("consume after the fence: %v", err)
	}
}

// Worker A consumed BEFORE the sweeper: the sweeper's refund finds and returns A's consumption, attempt 2 commits, and A's
// late bookkeeping finds the order paid by another key. Net: exactly one charge.
func TestMediaConsumeBeforeTheSweeperIsReturnedAndNetChargeIsOne(t *testing.T) {
	e := newMediaEnv(t, 100)
	const key = "fence-key-2"
	f := e.upload(100, "image/png")
	e.m.wallet = &oneShotWallet{mediaWallet: e.wallet, after: func() {
		e.ageAndSweep(orderIDFor(e.tenant, key)) // finds A's consumption and returns it, closes attempt 1
		if _, _, err := e.submit(key, 1, f); err != nil {
			t.Errorf("B: %v", err)
		}
	}}
	o, replayed, err := e.submit(key, 1, f)
	if err != nil || !replayed {
		t.Fatalf("A must replay B's order: %v %v", err, replayed)
	}
	if e.wallet.Balance() != 99 || !strings.HasSuffix(o.ConsumeKey, ":2") || len(e.wallet.refunded) != 1 || e.intentStates(o.ID) != "refunded,completed" {
		t.Fatalf("balance=%d key=%s refunds=%v intents=%s", e.wallet.Balance(), o.ConsumeKey, e.wallet.refunded, e.intentStates(o.ID))
	}
}

// refuseRefundWallet fails the first n refunds without performing them.
type refuseRefundWallet struct {
	*mediaWallet
	refuse atomic.Int32
}

func (w *refuseRefundWallet) RefundWallet(ctx context.Context, kind, tenant, consumeKey string, amount int64, refundKey, actor, reason string) error {
	if w.refuse.Add(-1) >= 0 {
		return domain.ErrUnitsUnavailable
	}
	return w.mediaWallet.RefundWallet(ctx, kind, tenant, consumeKey, amount, refundKey, actor, reason)
}

// An order exists, paid by attempt 1; a worker of attempt 2 consumed too (an extra charge). It must be returned through
// 'refunding'; when that refund fails the sweeper completes it, and the order is replayed without a second charge.
func TestMediaExtraChargeOfAnotherAttemptIsReturnedAndRetriedBySweeper(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	const key = "extra-key-1"
	paid, _, err := e.submit(key, 1, e.upload(100, "image/png"))
	if err != nil {
		t.Fatal(err)
	}
	mine := &domain.MediaOrder{ID: paid.ID, TenantID: e.tenant, OrderType: "photo", UnitsCharged: 1, ConsumeKey: domain.MediaConsumeKey(paid.ID, 2)}
	e.exec(`INSERT INTO media_order_intents(order_id,attempt,tenant_id,idempotency_key,request_hash,actor,amount,consume_key,state,unit_kind)
		VALUES($1,2,$2,$3,$4,'x',1,$5,'consumed','photo')`, paid.ID, e.tenant, key, paid.RequestHash, mine.ConsumeKey)
	if err = e.wallet.ConsumeWallet(ctx, "photo", e.tenant, 1, mine.ConsumeKey, "x", "x"); err != nil || e.wallet.Balance() != 98 {
		t.Fatal(err)
	}
	flaky := &refuseRefundWallet{mediaWallet: e.wallet}
	flaky.refuse.Store(1)
	e.m.wallet = flaky
	res, done, err := e.m.afterClosedAttempt(ctx, mine, 2, key, paid.RequestHash)
	if err != nil || !done || res.o.ID != paid.ID || !res.again {
		t.Fatalf("the order is replayed: %+v done=%v err=%v", res, done, err)
	}
	if e.intentStates(paid.ID) != "completed,refunding" || e.wallet.Balance() != 98 {
		t.Fatalf("a failed return stays refunding: intents=%s balance=%d", e.intentStates(paid.ID), e.wallet.Balance())
	}
	e.exec(`UPDATE media_order_intents SET updated_at = now() - interval '1 hour' WHERE order_id=$1 AND state='refunding'`, paid.ID)
	if refunds, _, err := e.m.Sweep(ctx); err != nil || refunds != 1 {
		t.Fatalf("sweeper: %d %v", refunds, err)
	}
	if e.intentStates(paid.ID) != "completed,refunded" || e.wallet.Balance() != 99 {
		t.Fatalf("net one charge after the sweeper: intents=%s balance=%d", e.intentStates(paid.ID), e.wallet.Balance())
	}
	// The same charge (order key == my key) is never refunded.
	same := &domain.MediaOrder{ID: paid.ID, TenantID: e.tenant, OrderType: "photo", UnitsCharged: 1, ConsumeKey: paid.ConsumeKey}
	e.m.wallet = e.wallet
	before := len(e.wallet.refunded)
	if _, done, err = e.m.afterClosedAttempt(ctx, same, 1, key, paid.RequestHash); err != nil || !done || len(e.wallet.refunded) != before || e.wallet.Balance() != 99 {
		t.Fatalf("the paying attempt must keep its charge: %v %v", err, done)
	}
}

// An administrator or a sweeper fences the key of a PENDING attempt before its consume: the fenced answer closes that attempt
// durably, so the very next iteration opens attempt+1 (it must not resume the same pending attempt) and one charge results.
func TestMediaFencedConsumeClosesThePendingAttemptAndOpensTheNextOne(t *testing.T) {
	e := newMediaEnv(t, 100)
	const key = "fence-key-3"
	id := orderIDFor(e.tenant, key)
	e.m.wallet = &oneShotWallet{mediaWallet: e.wallet, before: func() {
		e.wallet.mu.Lock()
		e.wallet.fenced[domain.MediaConsumeKey(id, 1)] = true
		e.wallet.mu.Unlock()
	}}
	o, replayed, err := e.submit(key, 2, e.upload(100, "image/png"))
	if err != nil || replayed {
		t.Fatalf("the submit must succeed on the first retry iteration: %v replayed=%v", err, replayed)
	}
	if e.intentStates(id) != "refunded,completed" || !strings.HasSuffix(o.ConsumeKey, ":2") || keysOf(e.wallet.consumed) != ":2" || e.wallet.Balance() != 98 {
		t.Fatalf("intents=%s key=%s consumed=%s balance=%d", e.intentStates(id), o.ConsumeKey, keysOf(e.wallet.consumed), e.wallet.Balance())
	}
	if e.wallet.consumeHits != 2 {
		t.Fatalf("exactly one fenced and one real consume, got %d wallet calls", e.wallet.consumeHits)
	}
}
