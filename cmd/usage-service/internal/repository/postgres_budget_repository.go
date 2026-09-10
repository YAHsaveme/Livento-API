package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

type PostgresBudgetRepository struct {
	db *pgxpool.Pool
}

func NewPostgresBudgetRepository(db *pgxpool.Pool) *PostgresBudgetRepository {
	return &PostgresBudgetRepository{db: db}
}

func (r *PostgresBudgetRepository) EvaluateAndReserve(ctx context.Context, request domain.BudgetEvaluationRequest, evaluator domain.BudgetEvaluator) (domain.BudgetDecision, error) {
	if r == nil || r.db == nil || evaluator == nil {
		return domain.BudgetDecision{}, fmt.Errorf("budget repository is not configured")
	}
	if err := request.Validate(); err != nil {
		return domain.BudgetDecision{}, err
	}

	tx, err := r.beginTenantTx(ctx, request.TenantID)
	if err != nil {
		return domain.BudgetDecision{}, err
	}
	defer tx.Rollback(ctx)

	if err := ensureBudgetPolicy(ctx, tx, request.TenantID); err != nil {
		return domain.BudgetDecision{}, err
	}
	policy, err := selectBudgetPolicy(ctx, tx, request.TenantID, true)
	if err != nil {
		return domain.BudgetDecision{}, err
	}
	if existing, fingerprint, found, err := selectBudgetDecision(ctx, tx, request.TenantID, request.RequestID); err != nil {
		return domain.BudgetDecision{}, err
	} else if found {
		if fingerprint != request.RequestFingerprint {
			return domain.BudgetDecision{}, fmt.Errorf("%w: request_id %q was evaluated with different inputs", domain.ErrBudgetRequestConflict, request.RequestID)
		}
		if err := tx.Commit(ctx); err != nil {
			return domain.BudgetDecision{}, fmt.Errorf("commit idempotent budget transaction: %w", err)
		}
		return existing, nil
	}

	now := time.Now().UTC()
	periodStart, periodEnd := monthlyPeriod(now)
	if err := expireReservations(ctx, tx, request.TenantID, now); err != nil {
		return domain.BudgetDecision{}, err
	}
	snapshot, err := selectBudgetSnapshot(ctx, tx, request.TenantID, periodStart, periodEnd, now)
	if err != nil {
		return domain.BudgetDecision{}, err
	}
	decision, err := evaluator(policy, snapshot, request)
	if err != nil {
		return domain.BudgetDecision{}, err
	}
	decision.ID = uuid.NewString()
	decision.CreatedAt = now

	metadataJSON, err := marshalObject(request.Metadata)
	if err != nil {
		return domain.BudgetDecision{}, fmt.Errorf("marshal budget request metadata: %w", err)
	}
	profileJSON, err := marshalOptionalProfile(decision.DowngradeProfile)
	if err != nil {
		return domain.BudgetDecision{}, fmt.Errorf("marshal budget downgrade profile: %w", err)
	}
	if err := insertBudgetDecision(ctx, tx, decision, request.RequestFingerprint, metadataJSON, profileJSON); err != nil {
		return domain.BudgetDecision{}, err
	}

	if decision.Action != domain.BudgetActionLock && decision.EffectiveEstimatedCost > 0 {
		expiresAt := now.Add(time.Duration(policy.ReservationTTLSeconds) * time.Second)
		if _, err := tx.Exec(ctx, `
INSERT INTO budget_reservations (
    id, tenant_id, decision_id, request_id, workload_type,
    original_estimated_cost_usd, reserved_cost_usd, currency, status,
    period_start, expires_at, metadata, created_at, updated_at
)
VALUES ($1, $2, $3, $4, $5, $6::numeric, $7::numeric, $8, 'active', $9, $10, $11::jsonb, $12, $12)
`, uuid.NewString(), request.TenantID, decision.ID, request.RequestID, request.WorkloadType,
			decision.OriginalEstimatedCost.USDString(), decision.EffectiveEstimatedCost.USDString(),
			decision.Currency, periodStart, expiresAt, string(metadataJSON), now); err != nil {
			return domain.BudgetDecision{}, fmt.Errorf("insert budget reservation: %w", err)
		}
		decision.ReservationExpiresAt = &expiresAt
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.BudgetDecision{}, fmt.Errorf("commit budget evaluation transaction: %w", err)
	}
	return decision, nil
}

func (r *PostgresBudgetRepository) ReleaseReservation(ctx context.Context, tenantID, requestID, reason string) error {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(requestID) == "" {
		return fmt.Errorf("%w: tenant_id and request_id are required", domain.ErrBudgetInvalid)
	}
	tx, err := r.beginTenantTx(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
UPDATE budget_reservations
SET status = 'released', released_at = CURRENT_TIMESTAMP, release_reason = NULLIF($3, '')
WHERE tenant_id = $1 AND request_id = $2 AND status = 'active'
`, tenantID, requestID, strings.TrimSpace(reason)); err != nil {
		return fmt.Errorf("release budget reservation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit budget reservation release: %w", err)
	}
	return nil
}

func (r *PostgresBudgetRepository) GetPolicy(ctx context.Context, tenantID string) (domain.BudgetPolicy, error) {
	tx, err := r.beginTenantTx(ctx, tenantID)
	if err != nil {
		return domain.BudgetPolicy{}, err
	}
	defer tx.Rollback(ctx)
	if err := ensureBudgetPolicy(ctx, tx, tenantID); err != nil {
		return domain.BudgetPolicy{}, err
	}
	policy, err := selectBudgetPolicy(ctx, tx, tenantID, false)
	if err != nil {
		return domain.BudgetPolicy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.BudgetPolicy{}, fmt.Errorf("commit budget policy read: %w", err)
	}
	return policy, nil
}

func (r *PostgresBudgetRepository) UpdatePolicy(ctx context.Context, update domain.BudgetPolicyUpdate) (domain.BudgetPolicy, error) {
	if update.ExpectedVersion <= 0 {
		return domain.BudgetPolicy{}, fmt.Errorf("%w: expected_version must be positive", domain.ErrBudgetInvalid)
	}
	prospective := domain.BudgetPolicy{
		TenantID: update.TenantID, Enabled: update.Enabled, Currency: "USD", MonthlyLimit: update.MonthlyLimit,
		DowngradeThresholdBPS: update.DowngradeThresholdBPS, LockThresholdBPS: update.LockThresholdBPS,
		ReservationTTLSeconds: update.ReservationTTLSeconds, DowngradeProfile: update.DowngradeProfile,
	}
	if err := prospective.Validate(); err != nil {
		return domain.BudgetPolicy{}, err
	}
	profileJSON, err := json.Marshal(update.DowngradeProfile)
	if err != nil {
		return domain.BudgetPolicy{}, fmt.Errorf("marshal budget policy profile: %w", err)
	}

	tx, err := r.beginTenantTx(ctx, update.TenantID)
	if err != nil {
		return domain.BudgetPolicy{}, err
	}
	defer tx.Rollback(ctx)
	if err := ensureBudgetPolicy(ctx, tx, update.TenantID); err != nil {
		return domain.BudgetPolicy{}, err
	}

	row := tx.QueryRow(ctx, `
UPDATE budget_policies
SET enabled = $2,
    monthly_limit_usd = $3::numeric,
    downgrade_threshold_bps = $4,
    lock_threshold_bps = $5,
    reservation_ttl_seconds = $6,
    downgrade_profile = $7::jsonb,
    updated_by = NULLIF($8, '')::uuid,
    version = version + 1
WHERE tenant_id = $1 AND version = $9
RETURNING tenant_id::text, enabled, currency, monthly_limit_usd::text,
          downgrade_threshold_bps, lock_threshold_bps, reservation_ttl_seconds,
          downgrade_profile, version, created_at, updated_at
`, update.TenantID, update.Enabled, update.MonthlyLimit.USDString(), update.DowngradeThresholdBPS,
		update.LockThresholdBPS, update.ReservationTTLSeconds, string(profileJSON), update.UpdatedBy, update.ExpectedVersion)
	policy, err := scanBudgetPolicy(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BudgetPolicy{}, domain.ErrBudgetVersionConflict
	}
	if err != nil {
		return domain.BudgetPolicy{}, fmt.Errorf("update budget policy: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.BudgetPolicy{}, fmt.Errorf("commit budget policy update: %w", err)
	}
	return policy, nil
}

func (r *PostgresBudgetRepository) GetSummary(ctx context.Context, tenantID string, now time.Time) (domain.BudgetSummary, error) {
	tx, err := r.beginTenantTx(ctx, tenantID)
	if err != nil {
		return domain.BudgetSummary{}, err
	}
	defer tx.Rollback(ctx)
	if err := ensureBudgetPolicy(ctx, tx, tenantID); err != nil {
		return domain.BudgetSummary{}, err
	}
	policy, err := selectBudgetPolicy(ctx, tx, tenantID, true)
	if err != nil {
		return domain.BudgetSummary{}, err
	}
	now = now.UTC()
	periodStart, periodEnd := monthlyPeriod(now)
	if err := expireReservations(ctx, tx, tenantID, now); err != nil {
		return domain.BudgetSummary{}, err
	}
	snapshot, err := selectBudgetSnapshot(ctx, tx, tenantID, periodStart, periodEnd, now)
	if err != nil {
		return domain.BudgetSummary{}, err
	}
	request := domain.BudgetEvaluationRequest{
		TenantID: tenantID, RequestID: "summary", WorkloadType: "summary", RequestFingerprint: "summary",
	}
	decision, err := domain.EvaluateBudget(policy, snapshot, request)
	if err != nil {
		return domain.BudgetSummary{}, err
	}
	used, err := addBudgetMoney(snapshot.ActualCost, snapshot.ReservedCost)
	if err != nil {
		return domain.BudgetSummary{}, err
	}
	remaining := domain.Money(0)
	if used < policy.MonthlyLimit {
		remaining = policy.MonthlyLimit - used
	}
	summary := domain.BudgetSummary{
		Policy: policy, Snapshot: snapshot, CurrentAction: decision.Action, CurrentReason: decision.Reason,
		UsedCost: used, RemainingCost: remaining, UtilizationBPS: decision.UtilizationBPS,
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.BudgetSummary{}, fmt.Errorf("commit budget summary transaction: %w", err)
	}
	return summary, nil
}

func (r *PostgresBudgetRepository) beginTenantTx(ctx context.Context, tenantID string) (pgx.Tx, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("budget repository is not configured")
	}
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrBudgetInvalid)
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin budget transaction: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		tx.Rollback(ctx)
		return nil, fmt.Errorf("set budget tenant context: %w", err)
	}
	return tx, nil
}

func ensureBudgetPolicy(ctx context.Context, tx pgx.Tx, tenantID string) error {
	command, err := tx.Exec(ctx, `
INSERT INTO budget_policies (tenant_id, monthly_limit_usd)
SELECT id,
       CASE
           WHEN COALESCE(config->>'monthly_budget_usd', '') ~ '^\d+(\.\d{1,6})?$'
               THEN (config->>'monthly_budget_usd')::numeric(18,6)
           ELSE 100.000000
       END
FROM tenants
WHERE id = $1
ON CONFLICT (tenant_id) DO NOTHING
`, tenantID)
	if err != nil {
		return fmt.Errorf("ensure tenant budget policy: %w", err)
	}
	if command.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM budget_policies WHERE tenant_id = $1)`, tenantID).Scan(&exists); err != nil {
			return fmt.Errorf("verify tenant budget policy: %w", err)
		}
		if !exists {
			return domain.ErrBudgetPolicyNotFound
		}
	}
	return nil
}

func selectBudgetPolicy(ctx context.Context, tx pgx.Tx, tenantID string, forUpdate bool) (domain.BudgetPolicy, error) {
	query := `
SELECT tenant_id::text, enabled, currency, monthly_limit_usd::text,
       downgrade_threshold_bps, lock_threshold_bps, reservation_ttl_seconds,
       downgrade_profile, version, created_at, updated_at
FROM budget_policies
WHERE tenant_id = $1`
	if forUpdate {
		query += " FOR UPDATE"
	}
	policy, err := scanBudgetPolicy(tx.QueryRow(ctx, query, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BudgetPolicy{}, domain.ErrBudgetPolicyNotFound
	}
	if err != nil {
		return domain.BudgetPolicy{}, fmt.Errorf("select budget policy: %w", err)
	}
	return policy, nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanBudgetPolicy(row rowScanner) (domain.BudgetPolicy, error) {
	var policy domain.BudgetPolicy
	var limitRaw string
	var profileJSON []byte
	if err := row.Scan(
		&policy.TenantID, &policy.Enabled, &policy.Currency, &limitRaw,
		&policy.DowngradeThresholdBPS, &policy.LockThresholdBPS, &policy.ReservationTTLSeconds,
		&profileJSON, &policy.Version, &policy.CreatedAt, &policy.UpdatedAt,
	); err != nil {
		return domain.BudgetPolicy{}, err
	}
	limit, err := domain.ParseUSD(limitRaw)
	if err != nil {
		return domain.BudgetPolicy{}, err
	}
	policy.MonthlyLimit = limit
	if err := json.Unmarshal(profileJSON, &policy.DowngradeProfile); err != nil {
		return domain.BudgetPolicy{}, err
	}
	return policy, policy.Validate()
}

func expireReservations(ctx context.Context, tx pgx.Tx, tenantID string, now time.Time) error {
	if _, err := tx.Exec(ctx, `
UPDATE budget_reservations
SET status = 'expired', release_reason = 'reservation_ttl_expired'
WHERE tenant_id = $1 AND status = 'active' AND expires_at <= $2
`, tenantID, now); err != nil {
		return fmt.Errorf("expire budget reservations: %w", err)
	}
	return nil
}

func selectBudgetSnapshot(ctx context.Context, tx pgx.Tx, tenantID string, periodStart, periodEnd, now time.Time) (domain.BudgetSnapshot, error) {
	var actualRaw, reservedRaw string
	if err := tx.QueryRow(ctx, `
SELECT
    COALESCE((SELECT SUM(amount_usd) FROM budget_cost_events
              WHERE tenant_id = $1 AND occurred_at >= $2 AND occurred_at < $3), 0)::text,
    COALESCE((SELECT SUM(reserved_cost_usd) FROM budget_reservations
              WHERE tenant_id = $1 AND period_start = $2 AND status = 'active' AND expires_at > $4), 0)::text
`, tenantID, periodStart, periodEnd, now).Scan(&actualRaw, &reservedRaw); err != nil {
		return domain.BudgetSnapshot{}, fmt.Errorf("select budget snapshot: %w", err)
	}
	actual, err := domain.ParseUSD(actualRaw)
	if err != nil {
		return domain.BudgetSnapshot{}, err
	}
	reserved, err := domain.ParseUSD(reservedRaw)
	if err != nil {
		return domain.BudgetSnapshot{}, err
	}
	return domain.BudgetSnapshot{
		PeriodStart: periodStart, PeriodEnd: periodEnd, ActualCost: actual, ReservedCost: reserved, EvaluatedAt: now,
	}, nil
}

func insertBudgetDecision(ctx context.Context, tx pgx.Tx, decision domain.BudgetDecision, fingerprint string, metadataJSON, profileJSON []byte) error {
	if _, err := tx.Exec(ctx, `
INSERT INTO budget_decisions (
    id, tenant_id, request_id, request_fingerprint, workload_type, action, reason, currency, policy_version,
    original_estimated_cost_usd, effective_estimated_cost_usd, actual_cost_usd, reserved_cost_usd,
    projected_cost_usd, remaining_cost_usd, monthly_limit_usd, downgrade_threshold_usd, lock_threshold_usd,
    utilization_bps, period_start, period_end, downgrade_profile, metadata, created_at
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9,
    $10::numeric, $11::numeric, $12::numeric, $13::numeric,
    $14::numeric, $15::numeric, $16::numeric, $17::numeric, $18::numeric,
    $19, $20, $21, $22::jsonb, $23::jsonb, $24
)
`, decision.ID, decision.TenantID, decision.RequestID, fingerprint, decision.WorkloadType, decision.Action,
		decision.Reason, decision.Currency, decision.PolicyVersion, decision.OriginalEstimatedCost.USDString(),
		decision.EffectiveEstimatedCost.USDString(), decision.ActualCost.USDString(), decision.ReservedCost.USDString(),
		decision.ProjectedCost.USDString(), decision.RemainingCost.USDString(), decision.MonthlyLimit.USDString(),
		decision.DowngradeThreshold.USDString(), decision.LockThreshold.USDString(), decision.UtilizationBPS,
		decision.PeriodStart, decision.PeriodEnd, nullableJSON(profileJSON), string(metadataJSON), decision.CreatedAt); err != nil {
		return fmt.Errorf("insert budget decision: %w", err)
	}
	return nil
}

func selectBudgetDecision(ctx context.Context, tx pgx.Tx, tenantID, requestID string) (domain.BudgetDecision, string, bool, error) {
	row := tx.QueryRow(ctx, `
SELECT d.id::text, d.tenant_id::text, d.request_id, d.request_fingerprint, d.workload_type,
       d.action, d.reason, d.currency, d.policy_version,
       d.original_estimated_cost_usd::text, d.effective_estimated_cost_usd::text,
       d.actual_cost_usd::text, d.reserved_cost_usd::text, d.projected_cost_usd::text,
       d.remaining_cost_usd::text, d.monthly_limit_usd::text,
       d.downgrade_threshold_usd::text, d.lock_threshold_usd::text,
       d.utilization_bps, d.period_start, d.period_end, d.downgrade_profile, d.created_at,
       CASE WHEN r.status = 'active' AND r.expires_at > CURRENT_TIMESTAMP THEN r.expires_at END
FROM budget_decisions d
LEFT JOIN budget_reservations r ON r.tenant_id = d.tenant_id AND r.request_id = d.request_id
WHERE d.tenant_id = $1 AND d.request_id = $2
`, tenantID, requestID)

	var decision domain.BudgetDecision
	var fingerprint string
	var amounts [9]string
	var profileJSON []byte
	if err := row.Scan(
		&decision.ID, &decision.TenantID, &decision.RequestID, &fingerprint, &decision.WorkloadType,
		&decision.Action, &decision.Reason, &decision.Currency, &decision.PolicyVersion,
		&amounts[0], &amounts[1], &amounts[2], &amounts[3], &amounts[4], &amounts[5], &amounts[6], &amounts[7], &amounts[8],
		&decision.UtilizationBPS, &decision.PeriodStart, &decision.PeriodEnd, &profileJSON, &decision.CreatedAt,
		&decision.ReservationExpiresAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.BudgetDecision{}, "", false, nil
		}
		return domain.BudgetDecision{}, "", false, fmt.Errorf("select existing budget decision: %w", err)
	}
	parsed := make([]domain.Money, len(amounts))
	for i, raw := range amounts {
		amount, err := domain.ParseUSD(raw)
		if err != nil {
			return domain.BudgetDecision{}, "", false, err
		}
		parsed[i] = amount
	}
	decision.OriginalEstimatedCost = parsed[0]
	decision.EffectiveEstimatedCost = parsed[1]
	decision.ActualCost = parsed[2]
	decision.ReservedCost = parsed[3]
	decision.ProjectedCost = parsed[4]
	decision.RemainingCost = parsed[5]
	decision.MonthlyLimit = parsed[6]
	decision.DowngradeThreshold = parsed[7]
	decision.LockThreshold = parsed[8]
	if len(profileJSON) > 0 {
		var profile domain.DowngradeProfile
		if err := json.Unmarshal(profileJSON, &profile); err != nil {
			return domain.BudgetDecision{}, "", false, err
		}
		decision.DowngradeProfile = &profile
	}
	return decision, fingerprint, true, nil
}

func marshalOptionalProfile(profile *domain.DowngradeProfile) ([]byte, error) {
	if profile == nil {
		return nil, nil
	}
	return json.Marshal(profile)
}

func nullableJSON(value []byte) any {
	if len(value) == 0 {
		return nil
	}
	return string(value)
}

func monthlyPeriod(now time.Time) (time.Time, time.Time) {
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}

func addBudgetMoney(left, right domain.Money) (domain.Money, error) {
	if left < 0 || right < 0 || int64(left) > int64(^uint64(0)>>1)-int64(right) {
		return 0, fmt.Errorf("invalid budget total")
	}
	return left + right, nil
}
