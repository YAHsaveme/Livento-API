package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type DBExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Begin(context.Context) (pgx.Tx, error)
}

type PostgresRepository struct {
	db       DBExecutor
	notifier SettlementNotifier
	// mediaNotifier queues the manual photo/video order emails (default: none).
	mediaNotifier MediaOrderNotifier
	mediaTeam     MediaTeamNotifier
	// feedbackTeam queues the internal email of a new customer feedback (default: none).
	feedbackTeam FeedbackTeamNotifier
	// afterLatestCheck is a test seam: it runs between the "is this the newest order" decision and the
	// subscription write, so a test can interleave a second settlement exactly there.
	afterLatestCheck func(orderID string)
}

// SettlementNotifier is the transactional port for notifications that must not be lost (email,
// M5). Implementations write into the SAME transaction as the state change, so a settlement or a
// credit grant can never exist without its notification intent. The default does nothing.
type SettlementNotifier interface {
	PaymentSettled(ctx context.Context, tx pgx.Tx, order domain.PaymentOrder) error
	CreditGranted(ctx context.Context, tx pgx.Tx, order domain.PaymentOrder) error
}

type noopNotifier struct{}

func (noopNotifier) PaymentSettled(context.Context, pgx.Tx, domain.PaymentOrder) error { return nil }
func (noopNotifier) CreditGranted(context.Context, pgx.Tx, domain.PaymentOrder) error  { return nil }

func NewPostgresRepository(db DBExecutor) *PostgresRepository {
	return &PostgresRepository{db: db, notifier: noopNotifier{}, mediaNotifier: noopMediaNotifier{}}
}

// WithNotifier installs the transactional notification port.
func (r *PostgresRepository) WithNotifier(notifier SettlementNotifier) *PostgresRepository {
	if notifier != nil {
		r.notifier = notifier
	}
	return r
}

func (r *PostgresRepository) ListActivePlans(ctx context.Context) ([]domain.ServicePlan, error) {
	return r.listActive(ctx, "plan")
}

// ListActiveTopups lists the minutes-only packs (never part of the plan catalog).
func (r *PostgresRepository) ListActiveTopups(ctx context.Context) ([]domain.ServicePlan, error) {
	return r.listActive(ctx, "topup")
}

func (r *PostgresRepository) listActive(ctx context.Context, kind string) ([]domain.ServicePlan, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, code, name, description, amount_vnd, original_amount_vnd,
		       monthly_equivalent_vnd, billing_period_months, billing_period_unit,
		       billing_period_count, features, benefit_groups, entitlements, badge,
		       value_note, cta_label, catalog_version, is_featured, checkout_enabled, live_credit_minutes, product_kind, credit_validity_seconds, photo_units, video_units
		FROM service_plans
		WHERE is_active = TRUE AND product_kind = $1 AND checkout_enabled
		ORDER BY sort_order, amount_vnd, code`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	plans := make([]domain.ServicePlan, 0)
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, *plan)
	}
	return plans, rows.Err()
}

func (r *PostgresRepository) ListEntitlementDefinitions(ctx context.Context) ([]domain.EntitlementDefinition, error) {
	rows, err := r.db.Query(ctx, `
		SELECT key, group_key, label, description, value_type, unit, enforcement_mode
		FROM plan_entitlement_definitions
		WHERE is_public = TRUE
		ORDER BY sort_order, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	definitions := make([]domain.EntitlementDefinition, 0)
	for rows.Next() {
		var definition domain.EntitlementDefinition
		if err := rows.Scan(
			&definition.Key, &definition.GroupKey, &definition.Label, &definition.Description,
			&definition.ValueType, &definition.Unit, &definition.EnforcementMode,
		); err != nil {
			return nil, err
		}
		definitions = append(definitions, definition)
	}
	return definitions, rows.Err()
}

func (r *PostgresRepository) GetActivePlanByCode(ctx context.Context, code string) (*domain.ServicePlan, error) {
	row := r.db.QueryRow(ctx, `
		SELECT id, code, name, description, amount_vnd, original_amount_vnd,
		       monthly_equivalent_vnd, billing_period_months, billing_period_unit,
		       billing_period_count, features, benefit_groups, entitlements, badge,
		       value_note, cta_label, catalog_version, is_featured, checkout_enabled, live_credit_minutes, product_kind, credit_validity_seconds, photo_units, video_units
		FROM service_plans
		WHERE code = $1 AND is_active = TRUE`, code)
	plan, err := scanPlan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return plan, err
}

type rowScanner interface {
	Scan(...any) error
}

func scanPlan(row rowScanner) (*domain.ServicePlan, error) {
	var plan domain.ServicePlan
	var features, benefitGroups, entitlements []byte
	if err := row.Scan(
		&plan.ID, &plan.Code, &plan.Name, &plan.Description, &plan.AmountVND,
		&plan.OriginalAmountVND, &plan.MonthlyEquivalentVND, &plan.BillingPeriodMonths,
		&plan.BillingPeriodUnit, &plan.BillingPeriodCount, &features, &benefitGroups,
		&entitlements, &plan.Badge, &plan.ValueNote, &plan.CTALabel,
		&plan.CatalogVersion, &plan.Featured, &plan.CheckoutEnabled, &plan.LiveCreditMinutes, &plan.ProductKind, &plan.CreditValiditySeconds, &plan.PhotoUnits, &plan.VideoUnits,
	); err != nil {
		return nil, err
	}
	if plan.LiveCreditMinutes != nil {
		plan.LiveMinutes = *plan.LiveCreditMinutes
	}
	if err := json.Unmarshal(features, &plan.Features); err != nil {
		return nil, fmt.Errorf("decode plan features: %w", err)
	}
	if err := json.Unmarshal(benefitGroups, &plan.BenefitGroups); err != nil {
		return nil, fmt.Errorf("decode plan benefit groups: %w", err)
	}
	if err := json.Unmarshal(entitlements, &plan.Entitlements); err != nil {
		return nil, fmt.Errorf("decode plan entitlements: %w", err)
	}
	return &plan, nil
}

func (r *PostgresRepository) CreateInquiry(ctx context.Context, inquiry *domain.Inquiry) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO customer_inquiries
			(user_id, full_name, email, phone, company, topic, message, source, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'new')
		RETURNING id, status, created_at`,
		inquiry.UserID, inquiry.FullName, inquiry.Email, inquiry.Phone, inquiry.Company,
		inquiry.Topic, inquiry.Message, inquiry.Source,
	).Scan(&inquiry.ID, &inquiry.Status, &inquiry.CreatedAt)
}

func (r *PostgresRepository) CreateConversation(ctx context.Context, conversation *domain.Conversation, firstMessage *domain.SupportMessage) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := tx.QueryRow(ctx, `
		INSERT INTO support_conversations (user_id, guest_token_hash, full_name, email, status)
		VALUES ($1, $2, $3, $4, 'open')
		RETURNING id, status, created_at`,
		conversation.UserID, conversation.GuestTokenHash, conversation.FullName, conversation.Email,
	).Scan(&conversation.ID, &conversation.Status, &conversation.CreatedAt); err != nil {
		return err
	}

	firstMessage.ConversationID = conversation.ID
	if err := tx.QueryRow(ctx, `
		INSERT INTO support_messages (conversation_id, role, content, provider, model)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at`,
		firstMessage.ConversationID, firstMessage.Role, firstMessage.Content,
		firstMessage.Provider, firstMessage.Model,
	).Scan(&firstMessage.ID, &firstMessage.CreatedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepository) AuthorizeConversation(ctx context.Context, conversationID string, tokenHash []byte) (bool, error) {
	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM support_conversations
			WHERE id = $1 AND guest_token_hash = $2 AND status = 'open'
		)`, conversationID, tokenHash).Scan(&allowed)
	return allowed, err
}

func (r *PostgresRepository) AddSupportMessage(ctx context.Context, message *domain.SupportMessage) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO support_messages (conversation_id, role, content, provider, model)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at`,
		message.ConversationID, message.Role, message.Content, message.Provider, message.Model,
	).Scan(&message.ID, &message.CreatedAt)
}

func (r *PostgresRepository) ListSupportMessages(ctx context.Context, conversationID string, limit int) ([]domain.SupportMessage, error) {
	if limit < 1 || limit > 50 {
		limit = 12
	}
	rows, err := r.db.Query(ctx, `
		SELECT id, conversation_id, role, content, provider, model, created_at
		FROM (
			SELECT id, conversation_id, role, content, provider, model, created_at
			FROM support_messages WHERE conversation_id = $1
			ORDER BY created_at DESC LIMIT $2
		) recent ORDER BY created_at`, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]domain.SupportMessage, 0)
	for rows.Next() {
		var message domain.SupportMessage
		if err := rows.Scan(&message.ID, &message.ConversationID, &message.Role, &message.Content, &message.Provider, &message.Model, &message.CreatedAt); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

func (r *PostgresRepository) CheckTenantMembership(ctx context.Context, tenantID, userID string) (bool, error) {
	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM tenant_members m JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.user_id = $2 AND u.is_active
		)`, tenantID, userID).Scan(&allowed)
	return allowed, err
}

func (r *PostgresRepository) GetPaymentOrderByIdempotency(ctx context.Context, tenantID, key string) (*domain.PaymentOrder, error) {
	return r.getPaymentOrder(ctx, `
		SELECT `+orderColumns+`
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.tenant_id = $1 AND po.idempotency_key = $2`, tenantID, key)
}

// CreatePaymentOrder also freezes, from the plan row in the same statement, the billing period and the
// plan/entitlement snapshots that settlement copies onto the subscription (frozen_*, migration 000095).
// The row is inserted only while the plan still has the price, units, catalog version, kind and validity
// the caller read, so everything frozen on the order comes from one state of the plan; otherwise nothing
// is written and ErrPlanChanged is returned.
func (r *PostgresRepository) CreatePaymentOrder(ctx context.Context, order *domain.PaymentOrder) error {
	err := r.db.QueryRow(ctx, `
		INSERT INTO payment_orders
			(tenant_id, user_id, plan_id, provider, provider_order_id, idempotency_key,
			 amount_vnd, currency, status, expires_at,
			 credit_grant_ms, plan_catalog_version, grant_key, grant_reason, id, product_kind, credit_validity_seconds,
			 frozen_period_unit, frozen_period_count, frozen_plan_snapshot, frozen_entitlements, photo_units_granted, video_units_granted)
		SELECT $1::uuid, $2::uuid, p.id, $4::text, $5::text, $6::text,
		       $7::bigint, 'VND', 'pending', $8::timestamptz,
		       $9::bigint, NULLIF($10::int, 0), NULLIF($11::text, ''), NULLIF($12::text, ''),
		       COALESCE(NULLIF($13::text, '')::uuid, gen_random_uuid()), COALESCE(NULLIF($14::text, ''), 'plan'), $15::bigint,
		       p.billing_period_unit, p.billing_period_count,
		       jsonb_build_object(
		           'code', p.code,
		           'name', p.name,
		           'amount_vnd', p.amount_vnd,
		           'original_amount_vnd', p.original_amount_vnd,
		           'monthly_equivalent_vnd', p.monthly_equivalent_vnd,
		           'billing_period_unit', p.billing_period_unit,
		           'billing_period_count', p.billing_period_count,
		           'benefit_groups', p.benefit_groups
		       ),
		       p.entitlements, $16::int, $17::int
		FROM service_plans p
		WHERE p.id = $3::uuid
		  AND p.amount_vnd = $7::bigint
		  AND COALESCE(p.live_credit_minutes, 0)::bigint * 60000 = $9::bigint
		  AND p.catalog_version = $10::int
		  AND p.product_kind = COALESCE(NULLIF($14::text, ''), 'plan')
		  AND p.credit_validity_seconds IS NOT DISTINCT FROM $15::bigint
		  AND p.photo_units = $16::int AND p.video_units = $17::int
		  AND p.is_active AND p.checkout_enabled
		FOR SHARE OF p
		RETURNING id, currency, status, created_at, credit_grant_status`,
		order.TenantID, order.UserID, order.PlanID, order.Provider, order.ProviderOrderID,
		order.IdempotencyKey, order.AmountVND, order.ExpiresAt,
		order.CreditGrantMS, order.PlanCatalogVersion, order.GrantKey, order.GrantReason, order.ID, order.ProductKind, order.CreditValiditySeconds, order.PhotoUnits, order.VideoUnits,
	).Scan(&order.ID, &order.Currency, &order.Status, &order.CreatedAt, &order.CreditGrantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrPlanChanged
	}
	return err
}

func (r *PostgresRepository) SetPaymentCheckout(ctx context.Context, orderID, checkoutURL, paymentLinkID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE payment_orders
		SET checkout_url = $2, provider_payment_link_id = NULLIF($3::text, ''), updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status = 'pending'`, orderID, checkoutURL, paymentLinkID)
	return err
}

func (r *PostgresRepository) NextPayOSOrderCode(ctx context.Context) (int64, error) {
	var code int64
	err := r.db.QueryRow(ctx, `SELECT nextval('payos_order_code_seq')`).Scan(&code)
	return code, err
}

func (r *PostgresRepository) SetPaymentFailed(ctx context.Context, orderID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE payment_orders SET status = 'failed', updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status = 'pending'`, orderID)
	return err
}

func (r *PostgresRepository) GetPaymentOrder(ctx context.Context, tenantID, orderID string) (*domain.PaymentOrder, error) {
	return r.getPaymentOrder(ctx, `
		SELECT `+orderColumns+`
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.tenant_id = $1 AND po.id = $2`, tenantID, orderID)
}

func (r *PostgresRepository) getPaymentOrder(ctx context.Context, query string, args ...any) (*domain.PaymentOrder, error) {
	order, err := scanOrder(r.db.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return order, err
}

// orderColumns is the single column list every order read uses (alias po = payment_orders,
// sp = service_plans), in the order scanOrder expects. The plan code is the one frozen at checkout
// (000095); an order without a snapshot reports the plan's current code.
const orderColumns = `po.id, po.tenant_id, po.user_id, po.plan_id, COALESCE(po.frozen_plan_snapshot->>'code', sp.code), po.provider,
	       po.provider_order_id, COALESCE(po.provider_transaction_id, ''),
	       po.idempotency_key, po.amount_vnd, po.currency, po.status,
	       COALESCE(po.checkout_url, ''), po.expires_at, po.paid_at, po.created_at,
	       po.credit_grant_ms, COALESCE(po.plan_catalog_version, 0), COALESCE(po.grant_key, ''),
	       COALESCE(po.grant_reason, ''), po.credit_grant_status, po.credit_granted_at,
	       po.settled_at, po.paid_after_expiry, COALESCE(po.provider_payment_link_id, ''),
	       po.credit_grant_attempts, sp.name, po.product_kind, po.credit_validity_seconds, po.photo_units_granted, po.video_units_granted`

func scanOrder(row rowScanner, extra ...any) (*domain.PaymentOrder, error) {
	var order domain.PaymentOrder
	dest := []any{
		&order.ID, &order.TenantID, &order.UserID, &order.PlanID, &order.PlanCode,
		&order.Provider, &order.ProviderOrderID, &order.ProviderTransactionID,
		&order.IdempotencyKey, &order.AmountVND, &order.Currency, &order.Status,
		&order.CheckoutURL, &order.ExpiresAt, &order.PaidAt, &order.CreatedAt,
		&order.CreditGrantMS, &order.PlanCatalogVersion, &order.GrantKey,
		&order.GrantReason, &order.CreditGrantStatus, &order.CreditGrantedAt,
		&order.SettledAt, &order.PaidAfterExpiry, &order.ProviderPaymentLinkID,
		&order.CreditGrantAttempts, &order.PlanName, &order.ProductKind, &order.CreditValiditySeconds, &order.PhotoUnits, &order.VideoUnits,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	return &order, nil
}

// ApplyPaymentCallback applies one VERIFIED provider callback inside a single transaction.
//
//   - The order row is locked, the amount must match, and the webhook event is deduplicated.
//   - A failed payment only moves an unsettled pending order to failed.
//   - A successful payment settles the ORDER exactly once, whatever its previous status (pending,
//     expired, cancelled or failed): one guarded UPDATE (settled_at IS NULL) decides; only the call
//     that wins applies the subscription and records the credit grant obligation and the
//     notification intent. Any other event for the same order changes nothing.
//   - The settlement also writes its money movement (finance_money_movements) and receipt intent in the same
//     transaction (OC3 ADR-001/005); a signed success that cannot settle its order is kept as a review item.
func (r *PostgresRepository) ApplyPaymentCallback(ctx context.Context, callback domain.PaymentCallback) (*domain.SettlementResult, error) {
	provider := callback.Provider
	if provider == "" {
		provider = domain.PaymentProviderMoMo
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	result, err := r.applyCallbackTx(ctx, tx, provider, callback, `po.provider = $1 AND po.provider_order_id = $2`, provider, callback.ProviderOrderID)
	if err != nil {
		var mismatch *settlementMismatch
		if errors.As(err, &mismatch) {
			_ = tx.Rollback(ctx)
			r.recordMismatch(ctx, provider, callback, mismatch)
			return nil, domain.ErrInvalidInput
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// applyCallbackTx is the settlement core shared by provider callbacks and approved bank-statement claims. It runs in
// the caller's transaction and never commits; orderWhere selects the order (alias po), which is locked.
func (r *PostgresRepository) applyCallbackTx(ctx context.Context, tx pgx.Tx, provider string, callback domain.PaymentCallback, orderWhere string, orderArgs ...any) (*domain.SettlementResult, error) {
	var periodUnit string
	var periodCount, catalogVersion int
	var planSnapshot, entitlementsSnapshot []byte
	// What the purchase delivers comes from the order's checkout snapshot (frozen_*, 000095); only an
	// order created before that migration (NULL snapshot) falls back to the current plan row.
	order, err := scanOrder(tx.QueryRow(ctx, `
		SELECT `+orderColumns+`,
		       COALESCE(po.frozen_period_unit, sp.billing_period_unit),
		       COALESCE(po.frozen_period_count, sp.billing_period_count),
		       COALESCE(po.frozen_plan_snapshot, jsonb_build_object(
		           'code', sp.code,
		           'name', sp.name,
		           'amount_vnd', sp.amount_vnd,
		           'original_amount_vnd', sp.original_amount_vnd,
		           'monthly_equivalent_vnd', sp.monthly_equivalent_vnd,
		           'billing_period_unit', sp.billing_period_unit,
		           'billing_period_count', sp.billing_period_count,
		           'benefit_groups', sp.benefit_groups
		       )),
		       COALESCE(po.frozen_entitlements, sp.entitlements),
		       CASE WHEN po.frozen_plan_snapshot IS NOT NULL THEN COALESCE(po.plan_catalog_version, sp.catalog_version)
		            ELSE sp.catalog_version END
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE `+orderWhere+`
		FOR UPDATE OF po`, orderArgs...),
		&periodUnit, &periodCount, &planSnapshot, &entitlementsSnapshot, &catalogVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if order.AmountVND != callback.AmountVND {
		if callback.ResultCode == 0 {
			return nil, &settlementMismatch{kind: "amount_mismatch", orderID: order.ID, tenant: order.TenantID,
				detail: map[string]any{"order_amount_vnd": order.AmountVND, "reported_amount_vnd": callback.AmountVND}}
		}
		return nil, domain.ErrInvalidInput
	}
	// The payment link saved at checkout is the identity of this order: a callback for another link
	// is refused and never replaces the saved one.
	if callback.PaymentLinkID != "" && order.ProviderPaymentLinkID != "" && callback.PaymentLinkID != order.ProviderPaymentLinkID {
		if callback.ResultCode == 0 {
			return nil, &settlementMismatch{kind: "payment_link_mismatch", orderID: order.ID, tenant: order.TenantID,
				detail: map[string]any{"reported_amount_vnd": callback.AmountVND}}
		}
		return nil, domain.ErrInvalidInput
	}

	command, err := tx.Exec(ctx, `
		INSERT INTO payment_webhook_events (provider, event_key, provider_order_id, payload)
		VALUES ($1, $2, $3, $4::jsonb)
		ON CONFLICT (provider, event_key) DO NOTHING`,
		provider, callback.EventKey, callback.ProviderOrderID, string(callback.Payload),
	)
	if err != nil {
		return nil, err
	}
	if command.RowsAffected() == 0 {
		return &domain.SettlementResult{Order: order}, nil // a replayed event: nothing changes (the caller commits)
	}

	settled, held := false, false
	if callback.ResultCode != 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE payment_orders SET status = 'failed', updated_at = CURRENT_TIMESTAMP
			WHERE id = $1 AND status = 'pending' AND settled_at IS NULL`, order.ID); err != nil {
			return nil, err
		}
	} else {
		// Money arrived for an order an OPERATOR cancelled: record the payment (paid, paid_after_expiry) but grant nothing and
		// leave the subscription alone; the operator reviews it and refunds or reinstates by hand.
		if order.Status == "cancelled" {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_order_events WHERE order_id = $1 AND event = 'cancelled_by_operator')`, order.ID).Scan(&held); err != nil {
				return nil, err
			}
		}
		command, err := tx.Exec(ctx, `
			UPDATE payment_orders
			SET paid_after_expiry = (status IN ('expired', 'cancelled')),
			    status = 'paid',
			    provider_transaction_id = NULLIF($2, ''),
			    provider_payment_link_id = COALESCE(provider_payment_link_id, NULLIF($3, '')),
			    paid_at = CURRENT_TIMESTAMP,
			    settled_at = CURRENT_TIMESTAMP,
			    credit_grant_status = CASE WHEN NOT $4::boolean AND (credit_grant_ms > 0 OR photo_units_granted > 0 OR video_units_granted > 0) THEN 'pending' ELSE 'none' END,
			    credit_grant_next_at = CASE WHEN NOT $4::boolean AND (credit_grant_ms > 0 OR photo_units_granted > 0 OR video_units_granted > 0) THEN CURRENT_TIMESTAMP END,
			    updated_at = CURRENT_TIMESTAMP
			WHERE id = $1 AND settled_at IS NULL`,
			order.ID, callback.ProviderTransactionID, callback.PaymentLinkID, held)
		if err != nil {
			return nil, err
		}
		settled = command.RowsAffected() == 1
		// A second, different successful payment for an order that was already settled: money arrived twice.
		if !settled && order.SettledAt != nil {
			ref := strings.TrimSpace(callback.ProviderTransactionID)
			if ref != "" && ref != strings.TrimSpace(order.ProviderTransactionID) {
				amount := callback.AmountVND
				if err := insertReviewItem(ctx, tx, reviewItem{Kind: "duplicate_payment", DedupeKey: "duplicate_payment:" + provider + ":" + callback.EventKey,
					Provider: provider, ExternalReference: ref, ProviderOrderID: order.ProviderOrderID, OrderID: order.ID, TenantID: order.TenantID,
					AmountVND: &amount, Detail: map[string]any{"reason": "success reported again with another bank reference for a settled order"}}); err != nil {
					return nil, err
				}
			}
		}
	}

	if settled {
		// Buying minutes never changes or extends the plan: only a subscription product moves customer_subscriptions.
		if order.ProductKind != "topup" && !held {
			if err := r.applySubscription(ctx, tx, order, provider, periodUnit, periodCount, catalogVersion, planSnapshot, entitlementsSnapshot); err != nil {
				return nil, err
			}
		}
		detail := settledDetail(provider, held)
		if callback.Evidence.SettledDetail != "" {
			detail = callback.Evidence.SettledDetail
		}
		actor := "system"
		if callback.Evidence.ApprovedBy != "" {
			actor = clip(callback.Evidence.ApprovedBy, 100)
		}
		if err := insertOrderEvent(ctx, tx, order.ID, actor, "settled", detail); err != nil {
			return nil, err
		}
		// OC3 ADR-001/005: the money movement and the receipt intent are part of the settlement itself.
		movementID, err := recordSettlementMovement(ctx, tx, order, provider, callback)
		if err != nil {
			return nil, err
		}
		if _, err := createReceiptIntent(ctx, tx, order.ID, movementID, domain.ReceiptKindPayment, ""); err != nil {
			return nil, err
		}
		if held {
			amount := order.AmountVND
			if err := insertReviewItem(ctx, tx, reviewItem{Kind: "paid_cancelled_order", DedupeKey: "paid_cancelled_order:" + order.ID,
				Provider: provider, ExternalReference: callback.ProviderTransactionID, ProviderOrderID: order.ProviderOrderID, OrderID: order.ID,
				TenantID: order.TenantID, AmountVND: &amount, Detail: map[string]any{"reason": "payment received after an operator cancelled the order; nothing granted"}}); err != nil {
				return nil, err
			}
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE payment_webhook_events SET processed_at = CURRENT_TIMESTAMP
		WHERE provider = $1 AND event_key = $2`, provider, callback.EventKey); err != nil {
		return nil, err
	}
	fresh, err := scanOrder(tx.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id WHERE po.id = $1`, order.ID))
	if err != nil {
		return nil, err
	}
	if settled {
		if err := r.notifier.PaymentSettled(ctx, tx, *fresh); err != nil {
			return nil, err
		}
	}
	return &domain.SettlementResult{Order: fresh, Settled: settled}, nil
}

// applySubscription adds the purchased period of a just-settled order to the tenant's subscription.
//
//   - Settlements of one tenant are serialized by a transaction-scoped advisory lock, taken AFTER the
//     order's own settlement write so that, under READ COMMITTED, each settlement sees the others that
//     committed before it.
//   - The purchased duration is always added, from the later of the current expiry and now, so buying
//     again mid-period never discards paid time and an older order settling late still contributes.
//   - The plan changes only when this order is the latest-created settled order of the tenant
//     (deterministic tie-break on the order id), so a late older payment never replaces a newer plan.
func (r *PostgresRepository) applySubscription(ctx context.Context, tx pgx.Tx, order *domain.PaymentOrder, provider, periodUnit string, periodCount, catalogVersion int, planSnapshot, entitlementsSnapshot []byte) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('customer_subscription:' || $1::text, 0))`, order.TenantID); err != nil {
		return err
	}
	var latest bool
	if err := tx.QueryRow(ctx, `
		SELECT NOT EXISTS (
			SELECT 1 FROM payment_orders later
			WHERE later.tenant_id = $1::uuid AND later.settled_at IS NOT NULL AND later.id <> $2::uuid
			  AND (later.created_at, later.id) > ($3::timestamptz, $2::uuid))`,
		order.TenantID, order.ID, order.CreatedAt).Scan(&latest); err != nil {
		return err
	}
	if r.afterLatestCheck != nil {
		r.afterLatestCheck(order.ID)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO customer_subscriptions
			(tenant_id, plan_id, status, provider, current_period_start, current_period_end,
			 plan_code_snapshot, plan_catalog_version, plan_snapshot, entitlements_snapshot)
		VALUES ($1::uuid, $2::uuid, 'active', $3::text, CURRENT_TIMESTAMP,
		        CURRENT_TIMESTAMP + CASE WHEN $4::text = 'day' THEN make_interval(days => $5::int) ELSE make_interval(months => $5::int) END,
		        $6::text, $10::int, $7::jsonb, $8::jsonb)
		ON CONFLICT (tenant_id) DO UPDATE SET
			current_period_start = CASE
				WHEN customer_subscriptions.status = 'active' AND customer_subscriptions.current_period_end > CURRENT_TIMESTAMP
				THEN customer_subscriptions.current_period_start ELSE CURRENT_TIMESTAMP END,
			current_period_end = GREATEST(
				CASE WHEN customer_subscriptions.status = 'active' THEN customer_subscriptions.current_period_end END,
				CURRENT_TIMESTAMP)
				+ CASE WHEN $4::text = 'day' THEN make_interval(days => $5::int) ELSE make_interval(months => $5::int) END,
			status = 'active',
			plan_id = CASE WHEN $9::boolean THEN EXCLUDED.plan_id ELSE customer_subscriptions.plan_id END,
			provider = CASE WHEN $9::boolean THEN EXCLUDED.provider ELSE customer_subscriptions.provider END,
			plan_code_snapshot = CASE WHEN $9::boolean THEN EXCLUDED.plan_code_snapshot ELSE customer_subscriptions.plan_code_snapshot END,
			plan_catalog_version = CASE WHEN $9::boolean THEN EXCLUDED.plan_catalog_version ELSE customer_subscriptions.plan_catalog_version END,
			plan_snapshot = CASE WHEN $9::boolean THEN EXCLUDED.plan_snapshot ELSE customer_subscriptions.plan_snapshot END,
			entitlements_snapshot = CASE WHEN $9::boolean THEN EXCLUDED.entitlements_snapshot ELSE customer_subscriptions.entitlements_snapshot END,
			updated_at = CURRENT_TIMESTAMP`,
		order.TenantID, order.PlanID, provider, periodUnit, periodCount, order.PlanCode,
		string(planSnapshot), string(entitlementsSnapshot), latest, catalogVersion)
	return err
}

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// insertOrderEvent appends to the money trail inside the caller's transaction.
func insertOrderEvent(ctx context.Context, tx execer, orderID, actor, event, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO payment_order_events (order_id, actor, event, detail) VALUES ($1::uuid, $2, $3, NULLIF($4, ''))`,
		orderID, actor, event, detail)
	return err
}

// FindPaymentOrderByProvider looks an order up by the provider-side id.
func (r *PostgresRepository) FindPaymentOrderByProvider(ctx context.Context, provider, providerOrderID string) (*domain.PaymentOrder, error) {
	return r.getPaymentOrder(ctx, `
		SELECT `+orderColumns+`
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.provider = $1 AND po.provider_order_id = $2`, provider, providerOrderID)
}

// ClaimCreditGrant takes the grant of ONE order for `lease` (used right after settlement and by the
// operator retry); it returns ErrNotFound when the order is not pending or is held by another claim.
func (r *PostgresRepository) ClaimCreditGrant(ctx context.Context, orderID string, lease time.Duration) (*domain.PaymentOrder, error) {
	order, err := scanOrder(r.db.QueryRow(ctx, `
		WITH claimed AS (
			UPDATE payment_orders
			SET credit_grant_next_at = CURRENT_TIMESTAMP + make_interval(secs => $2)
			WHERE id = $1 AND credit_grant_status = 'pending' AND (credit_grant_ms > 0 OR photo_units_granted > 0 OR video_units_granted > 0)
			  AND settled_at IS NOT NULL
			  AND (credit_grant_next_at IS NULL OR credit_grant_next_at <= CURRENT_TIMESTAMP)
			RETURNING *
		)
		SELECT `+orderColumns+`
		FROM claimed po JOIN service_plans sp ON sp.id = po.plan_id`, orderID, lease.Seconds()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return order, err
}

// ClaimDueCreditGrants claims due pending grants for the worker. Rows are skipped while another
// worker holds them; a crashed worker's claim simply lapses and the grant is retried (idempotent).
func (r *PostgresRepository) ClaimDueCreditGrants(ctx context.Context, limit int, lease time.Duration) ([]domain.PaymentOrder, error) {
	rows, err := r.db.Query(ctx, `
		WITH due AS (
			SELECT id FROM payment_orders
			WHERE credit_grant_status = 'pending' AND (credit_grant_ms > 0 OR photo_units_granted > 0 OR video_units_granted > 0) AND settled_at IS NOT NULL
			  AND credit_grant_next_at <= CURRENT_TIMESTAMP
			ORDER BY credit_grant_next_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE payment_orders
			SET credit_grant_next_at = CURRENT_TIMESTAMP + make_interval(secs => $2)
			WHERE id IN (SELECT id FROM due)
			RETURNING *
		)
		SELECT `+orderColumns+`
		FROM claimed po JOIN service_plans sp ON sp.id = po.plan_id`, limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectOrders(rows)
}

func collectOrders(rows pgx.Rows) ([]domain.PaymentOrder, error) {
	orders := make([]domain.PaymentOrder, 0)
	for rows.Next() {
		order, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, *order)
	}
	return orders, rows.Err()
}

// MarkCreditGranted records the delivered grant and, in the same transaction, the notification
// intent. Calling it again for an already granted order is a no-op.
func (r *PostgresRepository) MarkCreditGranted(ctx context.Context, orderID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	command, err := tx.Exec(ctx, `
		UPDATE payment_orders
		SET credit_grant_status = 'granted', credit_granted_at = CURRENT_TIMESTAMP,
		    credit_grant_next_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND credit_grant_status IN ('pending', 'failed')`, orderID)
	if err != nil {
		return err
	}
	if command.RowsAffected() == 1 {
		order, err := scanOrder(tx.QueryRow(ctx, `
			SELECT `+orderColumns+`
			FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id WHERE po.id = $1`, orderID))
		if err != nil {
			return err
		}
		if err := r.notifier.CreditGranted(ctx, tx, *order); err != nil {
			return err
		}
		if err := insertOrderEvent(ctx, tx, orderID, "system", "credit_granted", order.GrantKey); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// MarkCreditGrantAttempt counts a failed attempt and schedules the next one; failed=true parks the
// order as 'failed' (an operator resumes it with ResetCreditGrantForRetry) and records the event.
func (r *PostgresRepository) MarkCreditGrantAttempt(ctx context.Context, orderID string, failed bool, next time.Time) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	command, err := tx.Exec(ctx, `
		UPDATE payment_orders
		SET credit_grant_attempts = credit_grant_attempts + 1,
		    credit_grant_status = CASE WHEN $2 THEN 'failed' ELSE credit_grant_status END,
		    credit_grant_next_at = $3, updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND credit_grant_status = 'pending'`, orderID, failed, next)
	if err != nil {
		return err
	}
	if failed && command.RowsAffected() == 1 {
		if err := insertOrderEvent(ctx, tx, orderID, "system", "credit_grant_parked", ""); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ResetCreditGrantForRetry resumes a failed grant. The frozen payload and key are untouched, so the
// retry is the SAME grant (idempotent), never a new one. The operator and the request are recorded
// atomically with the reset.
func (r *PostgresRepository) ResetCreditGrantForRetry(ctx context.Context, orderID, operator string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	command, err := tx.Exec(ctx, `
		UPDATE payment_orders
		SET credit_grant_status = 'pending', credit_grant_attempts = 0,
		    credit_grant_next_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND credit_grant_status = 'failed' AND settled_at IS NOT NULL`, orderID)
	if err != nil {
		return err
	}
	if command.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	if err := insertOrderEvent(ctx, tx, orderID, operator, "credit_grant_retry_requested", ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// settledDetail marks a payment that arrived after an operator cancelled the order: nothing was granted, manual review needed.
func settledDetail(provider string, held bool) string {
	if held {
		return provider + " held_after_operator_cancel: no grant, review"
	}
	return provider
}

// ExpirePendingOrders marks unpaid, unsettled orders past their expiry as expired. A late payment
// still settles them (expired -> paid, flagged paid_after_expiry).
func (r *PostgresRepository) ExpirePendingOrders(ctx context.Context, now time.Time) (int64, error) {
	command, err := r.db.Exec(ctx, `
		UPDATE payment_orders SET status = 'expired', updated_at = CURRENT_TIMESTAMP
		WHERE status = 'pending' AND settled_at IS NULL AND expires_at < $1`, now)
	if err != nil {
		return 0, err
	}
	return command.RowsAffected(), nil
}

// ClaimOrdersToReconcile returns unsettled orders of a provider (pending, expired, cancelled or
// failed-after-checkout) created within `window`, not checked during the last `minGap`, so a lost
// webhook is found by asking the provider.
func (r *PostgresRepository) ClaimOrdersToReconcile(ctx context.Context, provider string, window, minGap time.Duration, limit int) ([]domain.PaymentOrder, error) {
	rows, err := r.db.Query(ctx, `
		WITH due AS (
			SELECT id FROM payment_orders
			WHERE provider = $1 AND settled_at IS NULL
			  AND status IN ('pending', 'expired', 'cancelled', 'failed')
			  AND COALESCE(checkout_url, '') <> ''
			  AND created_at > CURRENT_TIMESTAMP - make_interval(secs => $2)
			  AND (last_reconciled_at IS NULL
			       OR last_reconciled_at < CURRENT_TIMESTAMP - make_interval(secs => $3))
			ORDER BY created_at
			LIMIT $4
			FOR UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE payment_orders SET last_reconciled_at = CURRENT_TIMESTAMP
			WHERE id IN (SELECT id FROM due)
			RETURNING *
		)
		SELECT `+orderColumns+`
		FROM claimed po JOIN service_plans sp ON sp.id = po.plan_id`,
		provider, window.Seconds(), minGap.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectOrders(rows)
}

func (r *PostgresRepository) GetSubscription(ctx context.Context, tenantID string) (*domain.Subscription, error) {
	var subscription domain.Subscription
	var planSnapshot, entitlementsSnapshot []byte
	err := r.db.QueryRow(ctx, `
		SELECT cs.id, cs.tenant_id,
		       COALESCE(NULLIF(cs.plan_code_snapshot, ''), sp.code),
		       cs.plan_catalog_version, cs.status, cs.current_period_start,
		       cs.current_period_end, cs.provider, cs.plan_snapshot,
		       cs.entitlements_snapshot, cs.updated_at
		FROM customer_subscriptions cs JOIN service_plans sp ON sp.id = cs.plan_id
		WHERE cs.tenant_id = $1`, tenantID).Scan(
		&subscription.ID, &subscription.TenantID, &subscription.PlanCode,
		&subscription.PlanCatalogVersion, &subscription.Status, &subscription.CurrentPeriodStart,
		&subscription.CurrentPeriodEnd, &subscription.Provider, &planSnapshot,
		&entitlementsSnapshot, &subscription.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(planSnapshot, &subscription.PlanSnapshot); err != nil {
		return nil, fmt.Errorf("decode subscription plan snapshot: %w", err)
	}
	if err := json.Unmarshal(entitlementsSnapshot, &subscription.EntitlementsSnapshot); err != nil {
		return nil, fmt.Errorf("decode subscription entitlements: %w", err)
	}
	return &subscription, nil
}

func (r *PostgresRepository) ConsumeEntitlement(
	ctx context.Context,
	tenantID, entitlementKey, eventKey string,
	quantity int64,
) (*domain.EntitlementConsumption, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	command, err := tx.Exec(ctx, `
		INSERT INTO subscription_entitlement_events
			(tenant_id, entitlement_key, event_key, requested_quantity)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, entitlement_key, event_key) DO NOTHING`,
		tenantID, entitlementKey, eventKey, quantity,
	)
	if err != nil {
		return nil, err
	}
	if command.RowsAffected() == 0 {
		result, err := scanEntitlementEvent(tx.QueryRow(ctx, `
			SELECT tenant_id, plan_code, plan_catalog_version, entitlement_key,
			       event_key, requested_quantity, limit_quantity, used_after,
			       allowed, period_start, period_end
			FROM subscription_entitlement_events
			WHERE tenant_id = $1 AND entitlement_key = $2 AND event_key = $3`,
			tenantID, entitlementKey, eventKey,
		))
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return result, nil
	}

	var planCode string
	var planCatalogVersion int
	var entitlementsJSON []byte
	var periodStart, periodEnd time.Time
	err = tx.QueryRow(ctx, `
		WITH active_subscription AS (
			SELECT
				COALESCE(NULLIF(cs.plan_code_snapshot, ''), sp.code) AS plan_code,
				cs.plan_catalog_version,
				cs.entitlements_snapshot AS entitlements,
				cs.current_period_start AS period_start,
				cs.current_period_end AS period_end
			FROM customer_subscriptions cs
			JOIN service_plans sp ON sp.id = cs.plan_id
			WHERE cs.tenant_id = $1
			  AND cs.status = 'active'
			  AND cs.current_period_start IS NOT NULL
			  AND cs.current_period_end > CURRENT_TIMESTAMP
			LIMIT 1
		),
		effective_plan AS (
			SELECT plan_code, plan_catalog_version, entitlements, period_start, period_end
			FROM active_subscription
			UNION ALL
			SELECT sp.code, sp.catalog_version, sp.entitlements,
			       t.created_at, t.created_at + INTERVAL '100 years'
			FROM tenants t
			JOIN service_plans sp ON sp.code = 'free' AND sp.is_active = TRUE
			WHERE t.id = $1 AND NOT EXISTS (SELECT 1 FROM active_subscription)
		)
		SELECT ep.plan_code, ep.plan_catalog_version, ep.entitlements,
		       ep.period_start, ep.period_end
		FROM effective_plan ep
		JOIN plan_entitlement_definitions ped ON ped.key = $2
		WHERE ped.value_type = 'integer' AND ped.enforcement_mode = 'quota'
		LIMIT 1`,
		tenantID, entitlementKey,
	).Scan(&planCode, &planCatalogVersion, &entitlementsJSON, &periodStart, &periodEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	var entitlements map[string]interface{}
	if err := json.Unmarshal(entitlementsJSON, &entitlements); err != nil {
		return nil, fmt.Errorf("decode effective entitlements: %w", err)
	}
	rawLimit, ok := entitlements[entitlementKey].(float64)
	if !ok || rawLimit < 0 || rawLimit > math.MaxInt64 || math.Trunc(rawLimit) != rawLimit {
		return nil, domain.ErrInvalidInput
	}
	limitQuantity := int64(rawLimit)
	usedQuantity := int64(0)
	allowed := false
	if quantity <= limitQuantity {
		err = tx.QueryRow(ctx, `
			INSERT INTO subscription_entitlement_counters
				(tenant_id, entitlement_key, period_start, period_end, plan_code,
				 plan_catalog_version, limit_quantity, used_quantity)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (tenant_id, entitlement_key, period_start) DO UPDATE SET
				period_end = EXCLUDED.period_end,
				plan_code = EXCLUDED.plan_code,
				plan_catalog_version = EXCLUDED.plan_catalog_version,
				limit_quantity = EXCLUDED.limit_quantity,
				used_quantity = subscription_entitlement_counters.used_quantity + EXCLUDED.used_quantity,
				updated_at = CURRENT_TIMESTAMP
			WHERE subscription_entitlement_counters.used_quantity + EXCLUDED.used_quantity
			      <= EXCLUDED.limit_quantity
			RETURNING used_quantity`,
			tenantID, entitlementKey, periodStart, periodEnd, planCode,
			planCatalogVersion, limitQuantity, quantity,
		).Scan(&usedQuantity)
		if err == nil {
			allowed = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if !allowed {
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(used_quantity), 0)
			FROM subscription_entitlement_counters
			WHERE tenant_id = $1 AND entitlement_key = $2 AND period_start = $3`,
			tenantID, entitlementKey, periodStart,
		).Scan(&usedQuantity)
		if err != nil {
			return nil, err
		}
	}

	_, err = tx.Exec(ctx, `
		UPDATE subscription_entitlement_events
		SET plan_code = $4,
		    plan_catalog_version = $5,
		    limit_quantity = $6,
		    used_after = $7,
		    allowed = $8,
		    period_start = $9,
		    period_end = $10
		WHERE tenant_id = $1 AND entitlement_key = $2 AND event_key = $3`,
		tenantID, entitlementKey, eventKey, planCode, planCatalogVersion,
		limitQuantity, usedQuantity, allowed, periodStart, periodEnd,
	)
	if err != nil {
		return nil, err
	}
	result := &domain.EntitlementConsumption{
		TenantID: tenantID, PlanCode: planCode, PlanCatalogVersion: planCatalogVersion,
		EntitlementKey: entitlementKey, EventKey: eventKey, RequestedQuantity: quantity,
		LimitQuantity: limitQuantity, UsedQuantity: usedQuantity,
		RemainingQuantity: max(limitQuantity-usedQuantity, 0), Allowed: allowed,
		PeriodStart: periodStart, PeriodEnd: periodEnd,
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func scanEntitlementEvent(row rowScanner) (*domain.EntitlementConsumption, error) {
	var result domain.EntitlementConsumption
	if err := row.Scan(
		&result.TenantID, &result.PlanCode, &result.PlanCatalogVersion,
		&result.EntitlementKey, &result.EventKey, &result.RequestedQuantity,
		&result.LimitQuantity, &result.UsedQuantity, &result.Allowed,
		&result.PeriodStart, &result.PeriodEnd,
	); err != nil {
		return nil, err
	}
	result.RemainingQuantity = max(result.LimitQuantity-result.UsedQuantity, 0)
	return &result, nil
}
