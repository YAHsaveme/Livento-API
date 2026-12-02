package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Settlement evidence (OC3 ADR-001/004/005, migration 000121). Every order that becomes settled gets exactly one
// settlement movement in the same transaction (a deferred constraint trigger refuses the commit otherwise), and a
// receipt intent numbered from a gapless per-year counter.

const (
	effectiveFutureTolerance = 10 * time.Minute
	effectivePastTolerance   = 24 * time.Hour
	receiptStatement         = "Biên nhận thanh toán do LIVENTO phát hành. Không phải hóa đơn giá trị gia tăng/hóa đơn điện tử và không thay thế chứng từ ngân hàng."
)

// settlementMismatch is a signed, provider-confirmed success that cannot settle its order (wrong amount or payment
// link). The transaction rolls back; the caller records the review item outside it so the evidence is never lost.
type settlementMismatch struct {
	kind    string
	orderID string
	tenant  string
	detail  map[string]any
}

func (m *settlementMismatch) Error() string { return "settlement mismatch: " + m.kind }

type reviewItem struct {
	Kind, DedupeKey, Provider, ExternalReference, ProviderOrderID, OrderID, TenantID string
	AmountVND                                                                        *int64
	Detail                                                                           map[string]any
}

// insertReviewItem is idempotent on the dedupe key. db is the caller's transaction or the pool.
func insertReviewItem(ctx context.Context, db execer, item reviewItem) error {
	detail, err := json.Marshal(item.Detail)
	if err != nil || item.Detail == nil {
		detail = []byte(`{}`)
	}
	_, err = db.Exec(ctx, `
		INSERT INTO finance_review_items (kind, dedupe_key, provider, external_reference, provider_order_id, order_id, tenant_id, amount_vnd, detail)
		VALUES ($1, left($2, 300), NULLIF(left($3, 30), ''), NULLIF(left($4, 120), ''), NULLIF(left($5, 80), ''),
		        NULLIF($6, '')::uuid, NULLIF($7, '')::uuid, $8, $9::jsonb)
		ON CONFLICT (dedupe_key) DO NOTHING`,
		item.Kind, item.DedupeKey, item.Provider, item.ExternalReference, item.ProviderOrderID, item.OrderID, item.TenantID, item.AmountVND, string(detail))
	return err
}

// RecordReviewItem stores a review item outside any settlement transaction (unknown order, mismatches).
func (r *PostgresRepository) RecordReviewItem(ctx context.Context, kind, dedupeKey, provider, providerOrderID, reference string, amount int64, detail map[string]any) error {
	return insertReviewItem(ctx, r.db, reviewItem{Kind: kind, DedupeKey: dedupeKey, Provider: provider, ProviderOrderID: providerOrderID,
		ExternalReference: reference, AmountVND: &amount, Detail: detail})
}

func (r *PostgresRepository) recordMismatch(ctx context.Context, provider string, callback domain.PaymentCallback, m *settlementMismatch) {
	amount := callback.AmountVND
	detail := map[string]any{"reason": m.kind}
	for k, v := range m.detail {
		detail[k] = v
	}
	_ = insertReviewItem(ctx, r.db, reviewItem{Kind: "amount_mismatch", DedupeKey: m.kind + ":" + provider + ":" + callback.EventKey,
		Provider: provider, ExternalReference: callback.ProviderTransactionID, ProviderOrderID: callback.ProviderOrderID,
		OrderID: m.orderID, TenantID: m.tenant, AmountVND: &amount, Detail: detail})
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > n {
		return string([]rune(s)[:n])
	}
	return s
}

func defaultProvenance(provider string) string {
	if provider == domain.PaymentProviderMoMo {
		return domain.ProvenanceMoMoIPN
	}
	return domain.ProvenancePayOSWebhook
}

// recordSettlementMovement writes the settlement movement of a just-settled order and the review items its evidence
// calls for. A provider-confirmed payment whose bank reference already settled another order is still recorded (the
// provider confirmed THIS payment link) but without the reference, and flagged; a manual claim never reuses one.
func recordSettlementMovement(ctx context.Context, tx pgx.Tx, order *domain.PaymentOrder, provider string, callback domain.PaymentCallback) (string, error) {
	ev := callback.Evidence
	provenance := ev.Provenance
	if provenance == "" {
		provenance = defaultProvenance(provider)
	}
	manual := provenance == domain.ProvenanceBankStatement
	channel := provider
	if manual {
		channel = domain.ChannelBankTransfer
	}
	source := domain.EffectiveRecordedAt
	var effective *time.Time
	if ev.EffectiveAt != nil {
		effective = ev.EffectiveAt
		source = domain.EffectiveProviderSigned
		if manual {
			source = domain.EffectiveBankStatement
		}
	} else if manual {
		return "", fmt.Errorf("%w: a bank statement claim needs its bank time", domain.ErrInvalidInput)
	}
	match := ev.BeneficiaryMatch
	if match == "" {
		match = domain.BeneficiaryUnknown
	}
	recordedBy := clip(ev.RecordedBy, 100)
	if recordedBy == "" {
		recordedBy = "system:" + provider
	}
	var eventProvider, eventKey any
	if !manual {
		eventProvider, eventKey = provider, clip(callback.EventKey, 255)
	}
	reference := clip(callback.ProviderTransactionID, 120)
	insert := func(db pgx.Tx, ref string) (string, error) {
		var id string
		err := db.QueryRow(ctx, `
			INSERT INTO finance_money_movements (kind, order_id, tenant_id, amount_vnd, currency, effective_at, effective_at_source, effective_at_raw,
				provenance, channel, external_reference, beneficiary_account_last4, beneficiary_match, counterparty_name, counterparty_account_last4,
				counterparty_bank, source_event_provider, source_event_key, claim_id, recorded_by, approved_by)
			VALUES ('settlement', $1::uuid, $2::uuid, $3, 'VND', COALESCE($4::timestamptz, CURRENT_TIMESTAMP), $5, NULLIF($6, ''), $7, $8,
				NULLIF($9, ''), NULLIF($10, ''), $11, NULLIF($12, ''), NULLIF($13, ''), NULLIF($14, ''), $15, $16, NULLIF($17, '')::uuid, $18, NULLIF($19, ''))
			RETURNING id::text`,
			order.ID, order.TenantID, order.AmountVND, effective, source, clip(ev.EffectiveAtRaw, 64), provenance, channel,
			ref, domain.AccountLast4(ev.BeneficiaryAccount), match, clip(ev.CounterpartyName, 200), domain.AccountLast4(ev.CounterpartyAccount),
			clip(ev.CounterpartyBank, 120), eventProvider, eventKey, ev.ClaimID, recordedBy, clip(ev.ApprovedBy, 100)).Scan(&id)
		return id, err
	}
	sp, err := tx.Begin(ctx) // savepoint: a reference conflict must not abort the settlement transaction
	if err != nil {
		return "", err
	}
	id, err := insert(sp, reference)
	if err == nil {
		if err := sp.Commit(ctx); err != nil {
			return "", err
		}
	} else {
		_ = sp.Rollback(ctx)
		var pgErr *pgconn.PgError
		if manual || reference == "" || !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "uq_finance_movements_reference" {
			return "", err
		}
		if id, err = insert(tx, ""); err != nil {
			return "", err
		}
		amount := order.AmountVND
		if err := insertReviewItem(ctx, tx, reviewItem{Kind: "reference_conflict", DedupeKey: "reference_conflict:" + order.ID,
			Provider: provider, ExternalReference: reference, ProviderOrderID: order.ProviderOrderID, OrderID: order.ID, TenantID: order.TenantID,
			AmountVND: &amount, Detail: map[string]any{"reason": "bank reference already settled another order; recorded without it"}}); err != nil {
			return "", err
		}
	}
	amount := order.AmountVND
	if match == domain.BeneficiaryMismatched {
		if err := insertReviewItem(ctx, tx, reviewItem{Kind: "beneficiary_mismatch", DedupeKey: "beneficiary_mismatch:" + order.ID, Provider: provider,
			ExternalReference: reference, ProviderOrderID: order.ProviderOrderID, OrderID: order.ID, TenantID: order.TenantID, AmountVND: &amount,
			Detail: map[string]any{"receiving_account_last4": domain.AccountLast4(ev.BeneficiaryAccount)}}); err != nil {
			return "", err
		}
	}
	if effective != nil {
		now := time.Now()
		if effective.After(now.Add(effectiveFutureTolerance)) || effective.Before(order.CreatedAt.Add(-effectivePastTolerance)) {
			if err := insertReviewItem(ctx, tx, reviewItem{Kind: "effective_time_anomaly", DedupeKey: "effective_time_anomaly:" + order.ID,
				Provider: provider, ExternalReference: reference, OrderID: order.ID, TenantID: order.TenantID, AmountVND: &amount,
				Detail: map[string]any{"effective_at": effective.UTC().Format(time.RFC3339), "order_created_at": order.CreatedAt.UTC().Format(time.RFC3339)}}); err != nil {
				return "", err
			}
		}
	}
	return id, nil
}

// createReceiptIntent numbers and freezes the receipt of one movement (pending_render). The PDF is rendered later by
// the receipt worker; settlement never depends on rendering. A refund notice references the original receipt.
func createReceiptIntent(ctx context.Context, tx pgx.Tx, orderID, movementID, kind, relatedReceiptID string) (string, error) {
	prefix := "RC"
	if kind == domain.ReceiptKindRefund {
		prefix = "RF"
	}
	var series string
	if err := tx.QueryRow(ctx, `SELECT $1 || '-' || to_char(CURRENT_TIMESTAMP AT TIME ZONE 'Asia/Ho_Chi_Minh', 'YYYY')`, prefix).Scan(&series); err != nil {
		return "", err
	}
	var n int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO finance_document_counters (series, last_number) VALUES ($1, 1)
		ON CONFLICT (series) DO UPDATE SET last_number = finance_document_counters.last_number + 1
		RETURNING last_number`, series).Scan(&n); err != nil {
		return "", err
	}
	number := fmt.Sprintf("LVT-%s-%06d", series, n)
	var id string
	err := tx.QueryRow(ctx, `
		WITH snap AS (
			SELECT jsonb_build_object(
				'schema', 1,
				'document', $3::text,
				'receipt_number', $4::text,
				'issued_on', to_char(CURRENT_TIMESTAMP AT TIME ZONE 'Asia/Ho_Chi_Minh', 'YYYY-MM-DD'),
				'statement', $6::text,
				'order', jsonb_build_object(
					'order_id', o.id::text, 'order_code', o.provider_order_id,
					'plan_code', COALESCE(o.frozen_plan_snapshot->>'code', sp.code),
					'plan_name', COALESCE(o.frozen_plan_snapshot->>'name', sp.name),
					'product_kind', o.product_kind, 'live_minutes', o.credit_grant_ms / 60000,
					'photo_units', o.photo_units_granted, 'video_units', o.video_units_granted,
					'validity_days', o.credit_validity_seconds / 86400, 'order_amount_vnd', o.amount_vnd),
				'payment', jsonb_build_object(
					'kind', m.kind, 'amount_vnd', m.amount_vnd, 'currency', m.currency, 'channel', m.channel, 'provenance', m.provenance,
					'effective_at', to_char(m.effective_at AT TIME ZONE 'Asia/Ho_Chi_Minh', 'YYYY-MM-DD"T"HH24:MI:SS"+07:00"'),
					'effective_at_source', m.effective_at_source, 'reference_last4', right(m.external_reference, 4)),
				'customer', jsonb_build_object('workspace_name', t.name, 'purchaser_name', COALESCE(u.full_name, ''), 'purchaser_email', u.email),
				'related_receipt_number', (SELECT r.receipt_number FROM payment_receipts r WHERE r.id = NULLIF($5, '')::uuid)
			) AS doc
			FROM payment_orders o
			JOIN service_plans sp ON sp.id = o.plan_id
			JOIN tenants t ON t.id = o.tenant_id
			JOIN users u ON u.id = o.user_id
			JOIN finance_money_movements m ON m.id = $2::uuid AND m.order_id = o.id
			WHERE o.id = $1::uuid
		)
		INSERT INTO payment_receipts (kind, receipt_number, order_id, tenant_id, purchaser_user_id, movement_id, related_receipt_id, snapshot, snapshot_sha256)
		SELECT $3, $4, o.id, o.tenant_id, o.user_id, $2::uuid, NULLIF($5, '')::uuid, snap.doc, sha256(convert_to(snap.doc::text, 'UTF8'))
		FROM payment_orders o, snap WHERE o.id = $1::uuid
		RETURNING id::text`, orderID, movementID, kind, number, relatedReceiptID, receiptStatement).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("receipt intent: movement %s not found for order %s", movementID, orderID)
	}
	return id, err
}
