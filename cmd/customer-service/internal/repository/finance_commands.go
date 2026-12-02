package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Finance commands (OC3 ADR-003/004/006/009). Every command runs in one transaction, locks what it decides on and is
// idempotent per operator + Idempotency-Key where it creates something. Decisions are append-only facts.

const claimColumns = `c.id::text, c.kind, c.order_id::text, c.tenant_id::text, c.amount_vnd, c.bank_effective_at, c.bank_reference,
	c.beneficiary_account_last4, COALESCE(c.counterparty_name, ''), COALESCE(c.counterparty_account_last4, ''), COALESCE(c.counterparty_bank, ''),
	c.evidence_document_id::text, COALESCE(c.note, ''), c.state, c.proposed_by, c.proposed_at, COALESCE(c.decided_by, ''), c.decided_at,
	COALESCE(c.decision_reason, ''), COALESCE(c.movement_id::text, '')`

func scanClaim(row pgx.Row) (domain.ManualClaim, error) {
	var c domain.ManualClaim
	err := row.Scan(&c.ID, &c.Kind, &c.OrderID, &c.TenantID, &c.AmountVND, &c.BankEffectiveAt, &c.BankReference, &c.BeneficiaryAccountLast4,
		&c.CounterpartyName, &c.CounterpartyAccountLast4, &c.CounterpartyBank, &c.EvidenceDocumentID, &c.Note, &c.State, &c.ProposedBy,
		&c.ProposedAt, &c.DecidedBy, &c.DecidedAt, &c.DecisionReason, &c.MovementID)
	return c, err
}

func (r *PostgresRepository) GetClaim(ctx context.Context, id string) (domain.ManualClaim, error) {
	c, err := scanClaim(r.db.QueryRow(ctx, `SELECT `+claimColumns+` FROM finance_manual_claims c WHERE c.id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, domain.ErrNotFound
	}
	return c, err
}

// ProposeClaim records a manual bank-statement claim. requestHash identifies the request for the idempotency check.
func (r *PostgresRepository) ProposeClaim(ctx context.Context, actor domain.FinanceActor, idempotencyKey string, requestHash []byte, in domain.ManualClaimInput) (domain.ManualClaim, bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.ManualClaim{}, false, err
	}
	defer tx.Rollback(ctx)
	var existingHash []byte
	existing, err := scanClaim(tx.QueryRow(ctx, `SELECT `+claimColumns+` FROM finance_manual_claims c WHERE c.proposed_by = $1 AND c.idempotency_key = $2::uuid`,
		actor.Subject, idempotencyKey))
	if err == nil {
		if err := tx.QueryRow(ctx, `SELECT request_hash FROM finance_manual_claims WHERE id = $1::uuid`, existing.ID).Scan(&existingHash); err != nil {
			return domain.ManualClaim{}, false, err
		}
		if hex.EncodeToString(existingHash) != hex.EncodeToString(requestHash) {
			return domain.ManualClaim{}, false, domain.ErrClaimIdempotency
		}
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.ManualClaim{}, false, err
	}
	var tenant string
	var amount int64
	var settledAt *time.Time
	err = tx.QueryRow(ctx, `SELECT tenant_id::text, amount_vnd, settled_at FROM payment_orders WHERE id = $1::uuid FOR UPDATE`, in.OrderID).Scan(&tenant, &amount, &settledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ManualClaim{}, false, domain.ErrNotFound
	}
	if err != nil {
		return domain.ManualClaim{}, false, err
	}
	var evidenceOK bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM finance_evidence_documents WHERE id = $1::uuid)`, in.EvidenceDocumentID).Scan(&evidenceOK); err != nil {
		return domain.ManualClaim{}, false, err
	}
	if !evidenceOK {
		return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "EVIDENCE_NOT_FOUND"}
	}
	var referenceUsed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM finance_money_movements WHERE kind = $1 AND external_reference = $2)
		OR EXISTS (SELECT 1 FROM finance_manual_claims WHERE kind = $1 AND bank_reference = $2 AND state = 'proposed')`, in.Kind, in.BankReference).Scan(&referenceUsed); err != nil {
		return domain.ManualClaim{}, false, err
	}
	if referenceUsed {
		return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "REFERENCE_ALREADY_USED"}
	}
	switch in.Kind {
	case "settlement":
		if settledAt != nil {
			return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "ORDER_ALREADY_SETTLED"}
		}
		if in.AmountVND != amount {
			return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "AMOUNT_MISMATCH"}
		}
	case "refund":
		var settled, refunded, pending int64
		var hasRefundRecord bool
		if err := tx.QueryRow(ctx, `SELECT
				COALESCE((SELECT amount_vnd FROM finance_money_movements WHERE order_id = $1::uuid AND kind = 'settlement'), 0),
				COALESCE((SELECT sum(amount_vnd) FROM finance_money_movements WHERE order_id = $1::uuid AND kind = 'refund'), 0),
				COALESCE((SELECT sum(amount_vnd) FROM finance_manual_claims WHERE order_id = $1::uuid AND kind = 'refund' AND state = 'proposed'), 0),
				EXISTS (SELECT 1 FROM payment_order_refunds WHERE order_id = $1::uuid)`, in.OrderID).Scan(&settled, &refunded, &pending, &hasRefundRecord); err != nil {
			return domain.ManualClaim{}, false, err
		}
		if settled == 0 {
			return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "ORDER_NOT_SETTLED"}
		}
		if !hasRefundRecord {
			return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "REFUND_RECORD_REQUIRED"}
		}
		if refunded+pending+in.AmountVND > settled {
			return domain.ManualClaim{}, false, &domain.ClaimStateError{Code: "REFUND_EXCEEDS_SETTLEMENT"}
		}
	default:
		return domain.ManualClaim{}, false, domain.ErrInvalidInput
	}
	claim, err := scanClaim(tx.QueryRow(ctx, `
		INSERT INTO finance_manual_claims AS c (kind, order_id, tenant_id, amount_vnd, bank_effective_at, bank_reference, beneficiary_account_last4,
			counterparty_name, counterparty_account_last4, counterparty_bank, evidence_document_id, note, proposed_by, proposed_session,
			idempotency_key, request_hash)
		VALUES ($1, $2::uuid, $3::uuid, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''), $11::uuid, NULLIF($12, ''), $13, $14::uuid,
			$15::uuid, $16)
		RETURNING `+claimColumns,
		in.Kind, in.OrderID, tenant, in.AmountVND, in.BankEffectiveAt, in.BankReference, domain.AccountLast4(in.BeneficiaryAccount),
		clip(in.CounterpartyName, 200), domain.AccountLast4(in.CounterpartyAccount), clip(in.CounterpartyBank, 120), in.EvidenceDocumentID,
		clip(in.Note, 500), actor.Subject, actor.Session, idempotencyKey, requestHash))
	if err != nil {
		return domain.ManualClaim{}, false, err
	}
	if err := insertOrderEvent(ctx, tx, in.OrderID, actor.Subject, "claim_proposed", fmt.Sprintf("kind=%s amount_vnd=%d claim=%s", in.Kind, in.AmountVND, claim.ID)); err != nil {
		return domain.ManualClaim{}, false, err
	}
	if err := linkEvidence(ctx, tx, actor, in.EvidenceDocumentID, "claim", claim.ID); err != nil {
		return domain.ManualClaim{}, false, err
	}
	return claim, false, tx.Commit(ctx)
}

// ApproveClaim lets a SECOND operator turn a proposed claim into a money movement through the same guarded settlement
// path as provider callbacks. When the order was settled meanwhile (or the reference got used), the claim is rejected
// with that reason and a review item is opened; the returned error says why.
func (r *PostgresRepository) ApproveClaim(ctx context.Context, actor domain.FinanceActor, claimID string) (domain.ManualClaim, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.ManualClaim{}, err
	}
	defer tx.Rollback(ctx)
	claim, err := scanClaim(tx.QueryRow(ctx, `SELECT `+claimColumns+` FROM finance_manual_claims c WHERE c.id = $1::uuid FOR UPDATE`, claimID))
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, domain.ErrNotFound
	}
	if err != nil {
		return claim, err
	}
	if claim.State == "approved" && claim.DecidedBy == actor.Subject {
		return claim, nil // replayed approval
	}
	if claim.State != "proposed" {
		return claim, domain.ErrClaimNotProposed
	}
	if claim.ProposedBy == actor.Subject {
		return claim, domain.ErrClaimSameOperator
	}
	var provider, providerOrderID string
	var settledAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT provider, provider_order_id, settled_at FROM payment_orders WHERE id = $1::uuid FOR UPDATE`, claim.OrderID).
		Scan(&provider, &providerOrderID, &settledAt); err != nil {
		return claim, err
	}
	var referenceUsed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM finance_money_movements WHERE kind = $1 AND external_reference = $2)`, claim.Kind, claim.BankReference).Scan(&referenceUsed); err != nil {
		return claim, err
	}
	conflict := ""
	switch {
	case referenceUsed:
		conflict = "REFERENCE_ALREADY_USED"
	case claim.Kind == "settlement" && settledAt != nil:
		conflict = "ORDER_ALREADY_SETTLED"
	}
	if conflict != "" {
		return r.rejectWithConflict(ctx, tx, actor, claim, provider, providerOrderID, conflict)
	}
	var movementID string
	if claim.Kind == "settlement" {
		payload, _ := json.Marshal(map[string]any{"source": "bank_statement_claim", "claim_id": claim.ID, "approved_by": actor.Subject})
		effective := claim.BankEffectiveAt
		result, err := r.applyCallbackTx(ctx, tx, provider, domain.PaymentCallback{
			Provider: provider, EventKey: "manual:" + claim.ID, ProviderOrderID: providerOrderID, ProviderTransactionID: claim.BankReference,
			AmountVND: claim.AmountVND, ResultCode: 0, Payload: payload,
			Evidence: domain.SettlementEvidence{Provenance: domain.ProvenanceBankStatement, EffectiveAt: &effective,
				BeneficiaryAccount: claim.BeneficiaryAccountLast4, BeneficiaryMatch: domain.BeneficiaryMatched,
				CounterpartyName: claim.CounterpartyName, CounterpartyAccount: claim.CounterpartyAccountLast4, CounterpartyBank: claim.CounterpartyBank,
				ClaimID: claim.ID, RecordedBy: claim.ProposedBy, ApprovedBy: actor.Subject, SettledDetail: "bank_statement claim=" + claim.ID},
		}, `po.id = $1::uuid`, claim.OrderID)
		if err != nil {
			return claim, err
		}
		if !result.Settled {
			return claim, fmt.Errorf("claim %s: order %s did not settle", claim.ID, claim.OrderID)
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM finance_money_movements WHERE claim_id = $1::uuid`, claim.ID).Scan(&movementID); err != nil {
			return claim, err
		}
	} else {
		if err := tx.QueryRow(ctx, `
			INSERT INTO finance_money_movements (kind, order_id, tenant_id, amount_vnd, currency, effective_at, effective_at_source, provenance, channel,
				external_reference, beneficiary_account_last4, beneficiary_match, counterparty_name, counterparty_account_last4, counterparty_bank,
				claim_id, recorded_by, approved_by)
			VALUES ('refund', $1::uuid, $2::uuid, $3, 'VND', $4, 'bank_statement', 'bank_statement_reconciliation', 'bank_transfer', $5, $6, 'matched',
				NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''), $10::uuid, $11, $12)
			RETURNING id::text`,
			claim.OrderID, claim.TenantID, claim.AmountVND, claim.BankEffectiveAt, claim.BankReference, claim.BeneficiaryAccountLast4,
			claim.CounterpartyName, claim.CounterpartyAccountLast4, claim.CounterpartyBank, claim.ID, claim.ProposedBy, actor.Subject).Scan(&movementID); err != nil {
			return claim, err
		}
		if err := insertOrderEvent(ctx, tx, claim.OrderID, actor.Subject, "refund_disbursed", fmt.Sprintf("amount_vnd=%d claim=%s", claim.AmountVND, claim.ID)); err != nil {
			return claim, err
		}
		var original string
		err := tx.QueryRow(ctx, `SELECT r.id::text FROM payment_receipts r JOIN finance_money_movements m ON m.id = r.movement_id
			WHERE m.order_id = $1::uuid AND m.kind = 'settlement' AND r.kind = 'payment_receipt'`, claim.OrderID).Scan(&original)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return claim, err
		}
		if original != "" { // a legacy settlement without a receipt gets no refund notice (there is nothing to refer to)
			if _, err := createReceiptIntent(ctx, tx, claim.OrderID, movementID, domain.ReceiptKindRefund, original); err != nil {
				return claim, err
			}
		}
	}
	decided, err := scanClaim(tx.QueryRow(ctx, `
		UPDATE finance_manual_claims c SET state = 'approved', decided_by = $2, decided_session = $3::uuid, decided_at = CURRENT_TIMESTAMP,
			movement_id = $4::uuid
		WHERE c.id = $1::uuid AND c.state = 'proposed'
		RETURNING `+claimColumns, claim.ID, actor.Subject, actor.Session, movementID))
	if err != nil {
		return claim, err
	}
	if err := linkEvidence(ctx, tx, actor, claim.EvidenceDocumentID, "movement", movementID); err != nil {
		return claim, err
	}
	return decided, tx.Commit(ctx)
}

func (r *PostgresRepository) rejectWithConflict(ctx context.Context, tx pgx.Tx, actor domain.FinanceActor, claim domain.ManualClaim, provider, providerOrderID, code string) (domain.ManualClaim, error) {
	rejected, err := decideRejected(ctx, tx, actor, claim, "automatic: "+code)
	if err != nil {
		return claim, err
	}
	amount := claim.AmountVND
	if err := insertReviewItem(ctx, tx, reviewItem{Kind: "claim_conflict", DedupeKey: "claim_conflict:" + claim.ID, Provider: provider,
		ExternalReference: claim.BankReference, ProviderOrderID: providerOrderID, OrderID: claim.OrderID, TenantID: claim.TenantID, AmountVND: &amount,
		Detail: map[string]any{"reason": code, "claim_id": claim.ID}}); err != nil {
		return claim, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claim, err
	}
	return rejected, &domain.ClaimStateError{Code: code}
}

func decideRejected(ctx context.Context, tx pgx.Tx, actor domain.FinanceActor, claim domain.ManualClaim, reason string) (domain.ManualClaim, error) {
	rejected, err := scanClaim(tx.QueryRow(ctx, `
		UPDATE finance_manual_claims c SET state = 'rejected', decided_by = $2, decided_session = $3::uuid, decided_at = CURRENT_TIMESTAMP, decision_reason = $4
		WHERE c.id = $1::uuid AND c.state = 'proposed'
		RETURNING `+claimColumns, claim.ID, actor.Subject, actor.Session, clip(reason, 300)))
	if err != nil {
		return claim, err
	}
	return rejected, insertOrderEvent(ctx, tx, claim.OrderID, actor.Subject, "claim_rejected", clip("claim="+claim.ID+" "+reason, 200))
}

// RejectClaim decides a proposed claim as rejected (the proposer may withdraw it). A repeated rejection is a replay.
func (r *PostgresRepository) RejectClaim(ctx context.Context, actor domain.FinanceActor, claimID, reason string) (domain.ManualClaim, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.ManualClaim{}, err
	}
	defer tx.Rollback(ctx)
	claim, err := scanClaim(tx.QueryRow(ctx, `SELECT `+claimColumns+` FROM finance_manual_claims c WHERE c.id = $1::uuid FOR UPDATE`, claimID))
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, domain.ErrNotFound
	}
	if err != nil {
		return claim, err
	}
	if claim.State == "rejected" && claim.DecidedBy == actor.Subject {
		return claim, nil
	}
	if claim.State != "proposed" {
		return claim, domain.ErrClaimNotProposed
	}
	rejected, err := decideRejected(ctx, tx, actor, claim, reason)
	if err != nil {
		return claim, err
	}
	return rejected, tx.Commit(ctx)
}

func linkEvidence(ctx context.Context, tx pgx.Tx, actor domain.FinanceActor, documentID, targetKind, targetID string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO finance_evidence_links (document_id, target_kind, target_id, linked_by) VALUES ($1::uuid, $2, $3::uuid, $4)
		ON CONFLICT DO NOTHING`, documentID, targetKind, targetID, actor.Subject)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO finance_evidence_access_events (document_id, actor, session_id, action) VALUES ($1::uuid, $2, NULLIF($3, '')::uuid, 'linked')`,
		documentID, actor.Subject, actor.Session)
	return err
}

// LinkEvidence attaches an evidence document to an order, movement, claim, tenant or review item (append-only).
func (r *PostgresRepository) LinkEvidence(ctx context.Context, actor domain.FinanceActor, documentID, targetKind, targetID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM finance_evidence_documents WHERE id = $1::uuid)`, documentID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return domain.ErrNotFound
	}
	if err := linkEvidence(ctx, tx, actor, documentID, targetKind, targetID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const evidenceColumns = `d.id::text, d.kind, d.media_type, d.byte_size, encode(d.content_sha256, 'hex'), d.original_filename, COALESCE(d.description, ''),
	COALESCE(d.tenant_id::text, ''), COALESCE(d.redaction_of::text, ''), d.uploaded_by, d.uploaded_at, d.retention_until::text`

func scanEvidence(row pgx.Row, extra ...any) (domain.EvidenceDocument, error) {
	var d domain.EvidenceDocument
	err := row.Scan(append([]any{&d.ID, &d.Kind, &d.MediaType, &d.ByteSize, &d.SHA256, &d.OriginalFilename, &d.Description, &d.TenantID,
		&d.RedactionOf, &d.UploadedBy, &d.UploadedAt, &d.RetentionUntil}, extra...)...)
	return d, err
}

// UploadEvidence stores one private original (or a redacted copy). The same bytes uploaded again return the existing
// document (content-addressed, idempotent). retentionYears comes from configuration (default 10).
func (r *PostgresRepository) UploadEvidence(ctx context.Context, actor domain.FinanceActor, in domain.EvidenceUpload, retentionYears int) (domain.EvidenceDocument, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.EvidenceDocument{}, err
	}
	defer tx.Rollback(ctx)
	doc, err := scanEvidence(tx.QueryRow(ctx, `
		INSERT INTO finance_evidence_documents AS d (kind, media_type, byte_size, content, content_sha256, original_filename, description, tenant_id,
			redaction_of, uploaded_by, uploaded_session, retention_until)
		VALUES ($1, $2, $3, $4, sha256($4), $5, NULLIF($6, ''), NULLIF($7, '')::uuid, NULLIF($8, '')::uuid, $9, NULLIF($10, '')::uuid,
			(CURRENT_TIMESTAMP AT TIME ZONE 'Asia/Ho_Chi_Minh')::date + make_interval(years => $11))
		ON CONFLICT (content_sha256) DO NOTHING
		RETURNING `+evidenceColumns,
		in.Kind, in.MediaType, len(in.Content), in.Content, in.OriginalFilename, in.Description, in.TenantID, in.RedactionOf,
		actor.Subject, actor.Session, retentionYears))
	duplicate := false
	if errors.Is(err, pgx.ErrNoRows) {
		duplicate = true
		doc, err = scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+` FROM finance_evidence_documents d WHERE d.content_sha256 = sha256($1)`, in.Content))
	}
	if err != nil {
		return domain.EvidenceDocument{}, err
	}
	doc.Duplicate = duplicate
	if !duplicate {
		if _, err := tx.Exec(ctx, `INSERT INTO finance_evidence_access_events (document_id, actor, session_id, action) VALUES ($1::uuid, $2, NULLIF($3, '')::uuid, 'uploaded')`,
			doc.ID, actor.Subject, actor.Session); err != nil {
			return domain.EvidenceDocument{}, err
		}
	}
	return doc, tx.Commit(ctx)
}

// ReadEvidence returns the document with its bytes and logs the read in the same transaction (no log, no bytes).
func (r *PostgresRepository) ReadEvidence(ctx context.Context, actor domain.FinanceActor, id string) (domain.EvidenceDocument, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.EvidenceDocument{}, err
	}
	defer tx.Rollback(ctx)
	var content []byte
	doc, err := scanEvidence(tx.QueryRow(ctx, `SELECT `+evidenceColumns+`, d.content FROM finance_evidence_documents d WHERE d.id = $1::uuid`, id), &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return doc, domain.ErrNotFound
	}
	if err != nil {
		return doc, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO finance_evidence_access_events (document_id, actor, session_id, action) VALUES ($1::uuid, $2, NULLIF($3, '')::uuid, 'downloaded')`,
		doc.ID, actor.Subject, actor.Session); err != nil {
		return doc, err
	}
	doc.Content = content
	return doc, tx.Commit(ctx)
}

// SetTenantClassification changes the reporting population of one tenant (ADR-009). expectedVersion 0 creates; any
// other value must match the current version (optimistic concurrency).
func (r *PostgresRepository) SetTenantClassification(ctx context.Context, actor domain.FinanceActor, tenantID, classification, reason string, expectedVersion int64) (int64, error) {
	var version int64
	var err error
	if expectedVersion == 0 {
		err = r.db.QueryRow(ctx, `
			INSERT INTO finance_tenant_classifications (tenant_id, classification, reason, set_by) VALUES ($1::uuid, $2, $3, $4)
			ON CONFLICT (tenant_id) DO NOTHING
			RETURNING version`, tenantID, classification, clip(reason, 300), actor.Subject).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, &domain.ClaimStateError{Code: "CLASSIFICATION_EXISTS"}
		}
		return version, err
	}
	err = r.db.QueryRow(ctx, `
		UPDATE finance_tenant_classifications SET classification = $2, reason = $3, set_by = $4, set_at = CURRENT_TIMESTAMP, version = version + 1
		WHERE tenant_id = $1::uuid AND version = $5
		RETURNING version`, tenantID, classification, clip(reason, 300), actor.Subject, expectedVersion).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		// Either the tenant has no classification yet or the version moved: both are a conflict for this request.
		return 0, &domain.ClaimStateError{Code: "CLASSIFICATION_VERSION_CONFLICT"}
	}
	return version, err
}

// ResolveReviewItem closes an open review item with the operator's reason.
func (r *PostgresRepository) ResolveReviewItem(ctx context.Context, actor domain.FinanceActor, id, resolution string) error {
	tag, err := r.db.Exec(ctx, `UPDATE finance_review_items SET status = 'resolved', resolution = $2, resolved_by = $3, resolved_at = CURRENT_TIMESTAMP
		WHERE id = $1::uuid AND status = 'open'`, id, clip(resolution, 300), actor.Subject)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var status string
	err = r.db.QueryRow(ctx, `SELECT status FROM finance_review_items WHERE id = $1::uuid`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return err
	}
	return &domain.ClaimStateError{Code: "REVIEW_ITEM_ALREADY_RESOLVED"}
}
