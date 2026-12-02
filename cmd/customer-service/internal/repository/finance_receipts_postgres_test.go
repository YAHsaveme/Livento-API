package repository

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Real-Postgres suite for the OC3 receipt lifecycle (ADR-005): lease and attempt fencing, issue once, e-mail queued in
// the same transaction only to verified recipients, purchaser/owner/admin access with 404 for others, logged reads and
// the send-time eligibility check. Synthetic data and @example.test addresses only.

func (e *settleEnv) member(role string, verified bool) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash, email_verified_at) VALUES ($1, $2, 'x', CASE WHEN $3 THEN now() END)`, id, id+"@example.test", verified)
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, $3)`, e.tenant, id, role)
	return id
}

func (e *settleEnv) pendingReceipt(orderID string) ClaimedReceipt {
	e.t.Helper()
	claimed, err := e.repo.ClaimDueReceipts(context.Background(), 50, time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, c := range claimed {
		if c.OrderID == orderID {
			return c
		}
		_ = e.repo.MarkReceiptRenderFailed(context.Background(), c.ID, c.Attempts, time.Now(), "test: not this one") // release others
	}
	e.t.Fatalf("no due receipt for order %s", orderID)
	return ClaimedReceipt{}
}

func (e *settleEnv) outboxFor(receiptID string) map[string]string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT dedupe_key, to_email FROM email_outbox WHERE dedupe_key LIKE 'receipt:' || $1 || ':%'`, receiptID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, to string
		if err := rows.Scan(&k, &to); err != nil {
			e.t.Fatal(err)
		}
		out[k] = to
	}
	return out
}

func TestReceiptIsIssuedOnceByTheLeaseHolderWithItsEmails(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, e.tenant, e.user)
	e.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, e.user)
	plan := e.plan("fin-receipt", 499_000, nil)
	o := e.order(plan, "payos", "940"+uuid.NewString()[:6], 499_000, 0, time.Now())
	e.apply(cb(o, "fin-rc-1", 0))
	c := e.pendingReceipt(o.ID)

	// Two workers cannot both hold it.
	again, err := e.repo.ClaimDueReceipts(ctx, 50, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range again {
		if other.ID == c.ID {
			t.Fatal("a leased receipt is not claimed twice")
		}
		_ = e.repo.MarkReceiptRenderFailed(ctx, other.ID, other.Attempts, time.Now(), "test: release")
	}
	if _, err := e.repo.IssueReceipt(ctx, c.ID, c.Attempts+1, []byte(`{"name":"TEST ISSUER"}`), []byte("%PDF-1.4 TEST"), "test-1", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a stale attempt cannot issue: %v", err)
	}
	queued, err := e.repo.IssueReceipt(ctx, c.ID, c.Attempts, []byte(`{"name":"TEST ISSUER"}`), []byte("%PDF-1.4 TEST"), "test-1", []string{"finance@example.test"})
	if err != nil || queued != 2 {
		t.Fatalf("issued with the purchaser and the finance mailbox queued: %d %v", queued, err)
	}
	if _, err := e.repo.IssueReceipt(ctx, c.ID, c.Attempts, []byte(`{"name":"TEST ISSUER"}`), []byte("%PDF-1.4 OTHER"), "test-1", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an issued receipt is final: %v", err)
	}
	box := e.outboxFor(c.ID)
	if box["receipt:"+c.ID+":user:"+e.user] != e.user+"@example.test" || len(box) != 2 {
		t.Fatalf("one message per recipient, keyed by receipt and recipient: %v", box)
	}
	var payloadID string
	if err := e.pool.QueryRow(ctx, `SELECT payload->>'receipt_id' FROM email_outbox WHERE dedupe_key = $1`, "receipt:"+c.ID+":user:"+e.user).Scan(&payloadID); err != nil || payloadID != c.ID {
		t.Fatalf("the message names its receipt: %q %v", payloadID, err)
	}
}

func TestUnverifiedPurchaserGetsNoReceiptEmail(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, e.tenant, e.user)
	plan := e.plan("fin-receipt-unverified", 99_000, nil)
	o := e.order(plan, "payos", "941"+uuid.NewString()[:6], 99_000, 0, time.Now())
	e.apply(cb(o, "fin-rc-uv", 0))
	c := e.pendingReceipt(o.ID)
	if queued, err := e.repo.IssueReceipt(ctx, c.ID, c.Attempts, []byte(`{"name":"TEST"}`), []byte("%PDF-1.4 TEST"), "test-1", nil); err != nil || queued != 0 {
		t.Fatalf("an unverified address receives nothing: %d %v", queued, err)
	}
}

func TestReceiptAccessIsPurchaserOwnerOrAdminAndEveryReadIsLogged(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'member')`, e.tenant, e.user) // purchaser is a plain member
	owner := e.member("owner", true)
	admin := e.member("admin", true)
	colleague := e.member("member", true)
	outsider := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, outsider, outsider+"@example.test")
	plan := e.plan("fin-receipt-access", 249_000, nil)
	o := e.order(plan, "payos", "942"+uuid.NewString()[:6], 249_000, 0, time.Now())
	e.apply(cb(o, "fin-rc-acc", 0))
	c := e.pendingReceipt(o.ID)

	if _, err := e.repo.ReadReceiptPDF(ctx, e.tenant, e.user, c.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a pending receipt cannot be downloaded: %v", err)
	}
	if _, err := e.repo.IssueReceipt(ctx, c.ID, c.Attempts, []byte(`{"name":"TEST"}`), []byte("%PDF-1.4 ACCESS TEST"), "test-1", nil); err != nil {
		t.Fatal(err)
	}
	for who, uid := range map[string]string{"purchaser": e.user, "owner": owner, "admin": admin} {
		list, err := e.repo.ListReceipts(ctx, e.tenant, uid, 10, 0)
		if err != nil || len(list) != 1 || list[0].ID != c.ID || list[0].AmountVND != 249_000 {
			t.Fatalf("%s lists the receipt: %+v %v", who, list, err)
		}
		rc, err := e.repo.ReadReceiptPDF(ctx, e.tenant, uid, c.ID)
		if err != nil || string(rc.PDF) != "%PDF-1.4 ACCESS TEST" {
			t.Fatalf("%s downloads it: %v", who, err)
		}
	}
	for who, uid := range map[string]string{"colleague": colleague, "outsider": outsider} {
		if list, err := e.repo.ListReceipts(ctx, e.tenant, uid, 10, 0); err != nil || len(list) != 0 {
			t.Fatalf("%s sees nothing: %+v %v", who, list, err)
		}
		if _, err := e.repo.ReadReceiptPDF(ctx, e.tenant, uid, c.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("%s gets not found: %v", who, err)
		}
	}
	var reads int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_receipt_access_events WHERE receipt_id = $1 AND channel = 'customer_web'`, c.ID).Scan(&reads); err != nil || reads != 3 {
		t.Fatalf("three successful reads are logged, refused ones are not: %d %v", reads, err)
	}
	e.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, e.user)
	if _, ok, err := e.repo.ReceiptForEmail(ctx, c.ID, e.user, e.user+"@example.test"); err != nil || !ok {
		t.Fatalf("the verified purchaser is eligible at send time: %v %v", ok, err)
	}
	e.exec(`UPDATE users SET is_active = false WHERE id = $1`, e.user)
	if _, ok, err := e.repo.ReceiptForEmail(ctx, c.ID, e.user, e.user+"@example.test"); err != nil || ok {
		t.Fatalf("a deactivated purchaser is no longer eligible: %v %v", ok, err)
	}
	if _, ok, err := e.repo.ReceiptForEmail(ctx, c.ID, owner, owner+"@example.test"); err != nil || ok {
		t.Fatalf("only the purchaser receives the customer copy: %v %v", ok, err)
	}
}

func TestConcurrentRenderClaimsNeverShareAReceipt(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-receipt-claims", 50_000, nil)
	for i := 0; i < 4; i++ {
		o := e.order(plan, "payos", "943"+uuid.NewString()[:6], 50_000, 0, time.Now())
		e.apply(cb(o, "fin-rc-claim-"+o.ID[:8], 0))
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := e.repo.ClaimDueReceipts(context.Background(), 3, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			for _, c := range claimed {
				seen[c.ID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("receipt %s claimed %d times", id, n)
		}
	}
}
