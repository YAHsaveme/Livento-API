package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Receipt lifecycle (OC3 ADR-005). Rendering is a worker step fenced by a lease and the attempt counter; issuing and
// queueing the e-mails are one transaction; every customer read checks membership and role and is logged.

const receiptColumns = `r.id::text, r.kind, r.receipt_number, r.order_id::text, r.tenant_id::text, COALESCE(r.purchaser_user_id::text, ''),
	r.movement_id::text, COALESCE(r.related_receipt_id::text, ''), r.status, COALESCE((r.snapshot->'payment'->>'amount_vnd')::bigint, 0),
	r.issued_at, r.created_at`

func scanReceipt(row pgx.Row, extra ...any) (domain.Receipt, error) {
	var rc domain.Receipt
	err := row.Scan(append([]any{&rc.ID, &rc.Kind, &rc.Number, &rc.OrderID, &rc.TenantID, &rc.PurchaserUserID, &rc.MovementID,
		&rc.RelatedReceiptID, &rc.Status, &rc.AmountVND, &rc.IssuedAt, &rc.CreatedAt}, extra...)...)
	return rc, err
}

// ClaimedReceipt is a pending receipt leased to one renderer attempt.
type ClaimedReceipt struct {
	domain.Receipt
	Attempts int
}

// ClaimDueReceipts leases due pending receipts to this worker; a crashed worker's lease lapses and another one retries.
func (r *PostgresRepository) ClaimDueReceipts(ctx context.Context, limit int, lease time.Duration) ([]ClaimedReceipt, error) {
	rows, err := r.db.Query(ctx, `
		UPDATE payment_receipts r SET render_locked_until = CURRENT_TIMESTAMP + make_interval(secs => $2), render_attempts = r.render_attempts + 1
		WHERE r.id IN (
			SELECT id FROM payment_receipts
			WHERE status = 'pending_render' AND render_next_at <= CURRENT_TIMESTAMP
			  AND (render_locked_until IS NULL OR render_locked_until < CURRENT_TIMESTAMP)
			ORDER BY created_at, id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING `+receiptColumns+`, r.snapshot, r.render_attempts`, limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaimedReceipt
	for rows.Next() {
		var c ClaimedReceipt
		rc, err := scanReceipt(rows, &c.Snapshot, &c.Attempts)
		if err != nil {
			return nil, err
		}
		snapshot := c.Snapshot
		c.Receipt = rc
		c.Snapshot = snapshot
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkReceiptRenderFailed releases the lease and schedules the next attempt. reason is a short error kind, never the
// rendered content.
func (r *PostgresRepository) MarkReceiptRenderFailed(ctx context.Context, id string, attempts int, next time.Time, reason string) error {
	_, err := r.db.Exec(ctx, `UPDATE payment_receipts SET render_locked_until = NULL, render_next_at = $3, render_last_error = left($4, 200)
		WHERE id = $1::uuid AND status = 'pending_render' AND render_attempts = $2`, id, attempts, next, reason)
	return err
}

// ReceiptPayload is the render data of the receipt e-mail (no secrets, no full account numbers).
func receiptEmailPayload(kind, number string, snapshot []byte) map[string]any {
	var snap struct {
		Order   map[string]any `json:"order"`
		Payment map[string]any `json:"payment"`
	}
	_ = json.Unmarshal(snapshot, &snap)
	payload := map[string]any{"receipt_number": number, "kind": kind}
	if snap.Payment != nil {
		payload["amount_vnd"] = snap.Payment["amount_vnd"]
		payload["effective_at"] = snap.Payment["effective_at"]
	}
	if snap.Order != nil {
		payload["plan_name"] = snap.Order["plan_name"]
	}
	return payload
}

func financeMailboxKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:6])
}

// IssueReceipt stores the rendered PDF (only the attempt that holds the lease can) and, in the same transaction, queues
// the e-mails: the purchaser when active, verified and still a member, and every configured finance mailbox. Returns
// how many e-mails are queued (replays count once). A receipt issued by another attempt returns ErrNotFound.
func (r *PostgresRepository) IssueReceipt(ctx context.Context, id string, attempts int, issuer, pdf []byte, rendererVersion string, financeEmails []string) (int, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var tenant, purchaser, kind, number string
	var snapshot []byte
	err = tx.QueryRow(ctx, `
		UPDATE payment_receipts SET status = 'issued', pdf = $3, pdf_sha256 = sha256($3), issuer = $4::jsonb, renderer_version = $5,
			issued_at = CURRENT_TIMESTAMP, render_locked_until = NULL, render_last_error = NULL
		WHERE id = $1::uuid AND status = 'pending_render' AND render_attempts = $2 AND render_locked_until >= CURRENT_TIMESTAMP
		RETURNING tenant_id::text, COALESCE(purchaser_user_id::text, ''), kind, receipt_number, snapshot`,
		id, attempts, pdf, string(issuer), rendererVersion).Scan(&tenant, &purchaser, &kind, &number, &snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	body := receiptEmailPayload(kind, number, snapshot)
	body["receipt_id"] = id // the sender loads and verifies the stored PDF by this id at send time
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	queued := 0
	if purchaser != "" {
		var email string
		err := tx.QueryRow(ctx, `SELECT u.email FROM users u JOIN tenant_members tm ON tm.user_id = u.id AND tm.tenant_id = $2::uuid
			WHERE u.id = $1::uuid AND u.is_active AND u.email_verified_at IS NOT NULL AND btrim(u.email) <> ''`, purchaser, tenant).Scan(&email)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		if email != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO email_outbox (tenant_id, recipient_user_id, to_email, template, payload, dedupe_key)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5::jsonb, $6) ON CONFLICT (dedupe_key) DO NOTHING`,
				tenant, purchaser, email, kind, string(payload), "receipt:"+id+":user:"+purchaser); err != nil {
				return 0, err
			}
			queued++
		}
	}
	for _, mailbox := range financeEmails {
		if _, err := tx.Exec(ctx, `INSERT INTO email_outbox (tenant_id, recipient_user_id, to_email, template, payload, dedupe_key)
			VALUES ($1::uuid, NULL, $2, $3, $4::jsonb, $5) ON CONFLICT (dedupe_key) DO NOTHING`,
			tenant, mailbox, kind, string(payload), "receipt:"+id+":finance:"+financeMailboxKey(mailbox)); err != nil {
			return 0, err
		}
		queued++
	}
	return queued, tx.Commit(ctx)
}

// receiptAccess is the shared rule: an active member sees the receipts of orders they bought; owners and admins see
// every receipt of the workspace. Anything else is "not found" (no enumeration).
const receiptAccess = `EXISTS (SELECT 1 FROM tenant_members tm JOIN users u ON u.id = tm.user_id
	WHERE tm.tenant_id = r.tenant_id AND tm.user_id = $2::uuid AND u.is_active
	  AND (tm.role IN ('owner', 'admin') OR r.purchaser_user_id = $2::uuid))`

func (r *PostgresRepository) ListReceipts(ctx context.Context, tenantID, userID string, limit, offset int) ([]domain.Receipt, error) {
	rows, err := r.db.Query(ctx, `SELECT `+receiptColumns+` FROM payment_receipts r
		WHERE r.tenant_id = $1::uuid AND `+receiptAccess+`
		ORDER BY r.created_at DESC, r.id DESC LIMIT $3 OFFSET $4`, tenantID, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Receipt{}
	for rows.Next() {
		rc, err := scanReceipt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// ReadReceiptPDF returns an ISSUED receipt the user may read, after checking the stored hash, and logs the read in the
// same transaction.
func (r *PostgresRepository) ReadReceiptPDF(ctx context.Context, tenantID, userID, receiptID string) (domain.Receipt, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.Receipt{}, err
	}
	defer tx.Rollback(ctx)
	var pdf []byte
	var intact bool
	rc, err := scanReceipt(tx.QueryRow(ctx, `SELECT `+receiptColumns+`, r.pdf, r.pdf_sha256 = sha256(r.pdf) FROM payment_receipts r
		WHERE r.id = $3::uuid AND r.tenant_id = $1::uuid AND r.status = 'issued' AND `+receiptAccess, tenantID, userID, receiptID), &pdf, &intact)
	if errors.Is(err, pgx.ErrNoRows) {
		return rc, domain.ErrNotFound
	}
	if err != nil {
		return rc, err
	}
	if !intact {
		return rc, errors.New("receipt integrity check failed")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_receipt_access_events (receipt_id, tenant_id, actor, channel) VALUES ($1::uuid, $2::uuid, $3, 'customer_web')`,
		rc.ID, rc.TenantID, userID); err != nil {
		return rc, err
	}
	rc.PDF = pdf
	return rc, tx.Commit(ctx)
}

// ReadReceiptForAdmin returns an issued receipt for an authorized platform operator and logs the read.
func (r *PostgresRepository) ReadReceiptForAdmin(ctx context.Context, actor domain.FinanceActor, receiptID string) (domain.Receipt, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.Receipt{}, err
	}
	defer tx.Rollback(ctx)
	var pdf []byte
	var intact bool
	rc, err := scanReceipt(tx.QueryRow(ctx, `SELECT `+receiptColumns+`, r.pdf, r.pdf_sha256 = sha256(r.pdf) FROM payment_receipts r
		WHERE r.id = $1::uuid AND r.status = 'issued'`, receiptID), &pdf, &intact)
	if errors.Is(err, pgx.ErrNoRows) {
		return rc, domain.ErrNotFound
	}
	if err != nil {
		return rc, err
	}
	if !intact {
		return rc, errors.New("receipt integrity check failed")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_receipt_access_events (receipt_id, tenant_id, actor, channel) VALUES ($1::uuid, $2::uuid, $3, 'platform_admin')`,
		rc.ID, rc.TenantID, actor.Subject); err != nil {
		return rc, err
	}
	rc.PDF = pdf
	return rc, tx.Commit(ctx)
}

// ReceiptForEmail is the send-time check of a queued receipt e-mail: the receipt is issued and intact, and the
// recipient is still eligible (the purchaser still active, verified, a member and at the same address). A finance
// mailbox is checked against configuration by the caller. ok=false means the message must not be sent.
func (r *PostgresRepository) ReceiptForEmail(ctx context.Context, receiptID, recipientUserID, toEmail string) (domain.Receipt, bool, error) {
	var pdf []byte
	var intact, eligible bool
	rc, err := scanReceipt(r.db.QueryRow(ctx, `SELECT `+receiptColumns+`, r.pdf, r.pdf_sha256 = sha256(r.pdf),
		($2 = '' OR EXISTS (SELECT 1 FROM users u JOIN tenant_members tm ON tm.user_id = u.id AND tm.tenant_id = r.tenant_id
			WHERE u.id = NULLIF($2, '')::uuid AND u.is_active AND u.email_verified_at IS NOT NULL AND lower(u.email) = lower($3)
			  AND u.id = r.purchaser_user_id))
		FROM payment_receipts r WHERE r.id = $1::uuid AND r.status = 'issued'`, receiptID, recipientUserID, toEmail), &pdf, &intact, &eligible)
	if errors.Is(err, pgx.ErrNoRows) {
		return rc, false, nil
	}
	if err != nil {
		return rc, false, err
	}
	if !intact {
		return rc, false, errors.New("receipt integrity check failed")
	}
	rc.PDF = pdf
	return rc, eligible, nil
}
