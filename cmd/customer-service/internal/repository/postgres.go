package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	db DBExecutor
}

func NewPostgresRepository(db DBExecutor) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) ListActivePlans(ctx context.Context) ([]domain.ServicePlan, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, code, name, description, amount_vnd, original_amount_vnd,
		       monthly_equivalent_vnd, billing_period_months, billing_period_unit,
		       billing_period_count, features, benefit_groups, entitlements, badge,
		       value_note, cta_label, catalog_version, is_featured, checkout_enabled
		FROM service_plans
		WHERE is_active = TRUE
		ORDER BY sort_order, amount_vnd, code`)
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
		       value_note, cta_label, catalog_version, is_featured, checkout_enabled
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
		&plan.CatalogVersion, &plan.Featured, &plan.CheckoutEnabled,
	); err != nil {
		return nil, err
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
			SELECT 1 FROM tenant_members WHERE tenant_id = $1 AND user_id = $2
		)`, tenantID, userID).Scan(&allowed)
	return allowed, err
}

func (r *PostgresRepository) GetPaymentOrderByIdempotency(ctx context.Context, tenantID, key string) (*domain.PaymentOrder, error) {
	return r.getPaymentOrder(ctx, `
		SELECT po.id, po.tenant_id, po.user_id, po.plan_id, sp.code, po.provider,
		       po.provider_order_id, COALESCE(po.provider_transaction_id, ''),
		       po.idempotency_key, po.amount_vnd, po.currency, po.status,
		       COALESCE(po.checkout_url, ''), po.expires_at, po.paid_at, po.created_at
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.tenant_id = $1 AND po.idempotency_key = $2`, tenantID, key)
}

func (r *PostgresRepository) CreatePaymentOrder(ctx context.Context, order *domain.PaymentOrder) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO payment_orders
			(tenant_id, user_id, plan_id, provider, provider_order_id, idempotency_key,
			 amount_vnd, currency, status, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'VND', 'pending', $8)
		RETURNING id, currency, status, created_at`,
		order.TenantID, order.UserID, order.PlanID, order.Provider, order.ProviderOrderID,
		order.IdempotencyKey, order.AmountVND, order.ExpiresAt,
	).Scan(&order.ID, &order.Currency, &order.Status, &order.CreatedAt)
}

func (r *PostgresRepository) SetPaymentCheckout(ctx context.Context, orderID, checkoutURL string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE payment_orders SET checkout_url = $2, updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status = 'pending'`, orderID, checkoutURL)
	return err
}

func (r *PostgresRepository) SetPaymentFailed(ctx context.Context, orderID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE payment_orders SET status = 'failed', updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status = 'pending'`, orderID)
	return err
}

func (r *PostgresRepository) GetPaymentOrder(ctx context.Context, tenantID, orderID string) (*domain.PaymentOrder, error) {
	return r.getPaymentOrder(ctx, `
		SELECT po.id, po.tenant_id, po.user_id, po.plan_id, sp.code, po.provider,
		       po.provider_order_id, COALESCE(po.provider_transaction_id, ''),
		       po.idempotency_key, po.amount_vnd, po.currency, po.status,
		       COALESCE(po.checkout_url, ''), po.expires_at, po.paid_at, po.created_at
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.tenant_id = $1 AND po.id = $2`, tenantID, orderID)
}

func (r *PostgresRepository) getPaymentOrder(ctx context.Context, query string, args ...any) (*domain.PaymentOrder, error) {
	var order domain.PaymentOrder
	err := r.db.QueryRow(ctx, query, args...).Scan(
		&order.ID, &order.TenantID, &order.UserID, &order.PlanID, &order.PlanCode,
		&order.Provider, &order.ProviderOrderID, &order.ProviderTransactionID,
		&order.IdempotencyKey, &order.AmountVND, &order.Currency, &order.Status,
		&order.CheckoutURL, &order.ExpiresAt, &order.PaidAt, &order.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &order, err
}

func (r *PostgresRepository) ApplyPaymentCallback(ctx context.Context, callback domain.PaymentCallback) (*domain.PaymentOrder, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var order domain.PaymentOrder
	var periodUnit string
	var periodCount int
	var planSnapshot, entitlementsSnapshot []byte
	err = tx.QueryRow(ctx, `
		SELECT po.id, po.tenant_id, po.user_id, po.plan_id, sp.code, po.provider,
		       po.provider_order_id, COALESCE(po.provider_transaction_id, ''),
		       po.idempotency_key, po.amount_vnd, po.currency, po.status,
		       COALESCE(po.checkout_url, ''), po.expires_at, po.paid_at, po.created_at,
		       sp.billing_period_unit, sp.billing_period_count,
		       jsonb_build_object(
		           'code', sp.code,
		           'name', sp.name,
		           'amount_vnd', sp.amount_vnd,
		           'original_amount_vnd', sp.original_amount_vnd,
		           'monthly_equivalent_vnd', sp.monthly_equivalent_vnd,
		           'billing_period_unit', sp.billing_period_unit,
		           'billing_period_count', sp.billing_period_count,
		           'benefit_groups', sp.benefit_groups
		       ),
		       sp.entitlements
		FROM payment_orders po JOIN service_plans sp ON sp.id = po.plan_id
		WHERE po.provider = 'momo' AND po.provider_order_id = $1
		FOR UPDATE`, callback.ProviderOrderID).Scan(
		&order.ID, &order.TenantID, &order.UserID, &order.PlanID, &order.PlanCode,
		&order.Provider, &order.ProviderOrderID, &order.ProviderTransactionID,
		&order.IdempotencyKey, &order.AmountVND, &order.Currency, &order.Status,
		&order.CheckoutURL, &order.ExpiresAt, &order.PaidAt, &order.CreatedAt,
		&periodUnit, &periodCount, &planSnapshot, &entitlementsSnapshot,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if order.AmountVND != callback.AmountVND {
		return nil, domain.ErrInvalidInput
	}

	command, err := tx.Exec(ctx, `
		INSERT INTO payment_webhook_events (provider, event_key, provider_order_id, payload)
		VALUES ('momo', $1, $2, $3::jsonb)
		ON CONFLICT (provider, event_key) DO NOTHING`,
		callback.EventKey, callback.ProviderOrderID, string(callback.Payload),
	)
	if err != nil {
		return nil, err
	}
	if command.RowsAffected() == 0 {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &order, nil
	}

	status := domain.PaymentFailed
	if callback.ResultCode == 0 {
		status = domain.PaymentPaid
	}
	err = tx.QueryRow(ctx, `
		UPDATE payment_orders
		SET status = CASE WHEN status = 'paid' THEN status ELSE $2 END,
		    provider_transaction_id = CASE WHEN $2 = 'paid' THEN $3 ELSE provider_transaction_id END,
		    paid_at = CASE WHEN $2 = 'paid' AND paid_at IS NULL THEN CURRENT_TIMESTAMP ELSE paid_at END,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1
		RETURNING status, provider_transaction_id, paid_at`,
		order.ID, status, callback.ProviderTransactionID,
	).Scan(&order.Status, &order.ProviderTransactionID, &order.PaidAt)
	if err != nil {
		return nil, err
	}

	if order.Status == domain.PaymentPaid {
		_, err = tx.Exec(ctx, `
			INSERT INTO customer_subscriptions
				(tenant_id, plan_id, status, provider, current_period_start, current_period_end,
				 plan_code_snapshot, plan_catalog_version, plan_snapshot, entitlements_snapshot)
			VALUES ($1, $2, 'active', 'momo', CURRENT_TIMESTAMP,
			        CURRENT_TIMESTAMP + CASE
			            WHEN $3 = 'day' THEN make_interval(days => $4)
			            ELSE make_interval(months => $4)
			        END,
			        $5, (SELECT catalog_version FROM service_plans WHERE id = $2),
			        $6::jsonb, $7::jsonb)
			ON CONFLICT (tenant_id) DO UPDATE SET
				plan_id = EXCLUDED.plan_id,
				status = 'active',
				provider = EXCLUDED.provider,
				current_period_start = EXCLUDED.current_period_start,
				current_period_end = EXCLUDED.current_period_end,
				plan_code_snapshot = EXCLUDED.plan_code_snapshot,
				plan_catalog_version = EXCLUDED.plan_catalog_version,
				plan_snapshot = EXCLUDED.plan_snapshot,
				entitlements_snapshot = EXCLUDED.entitlements_snapshot,
				updated_at = CURRENT_TIMESTAMP`,
			order.TenantID, order.PlanID, periodUnit, periodCount, order.PlanCode,
			string(planSnapshot), string(entitlementsSnapshot),
		)
		if err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE payment_webhook_events SET processed_at = CURRENT_TIMESTAMP
		WHERE provider = 'momo' AND event_key = $1`, callback.EventKey); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &order, nil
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
