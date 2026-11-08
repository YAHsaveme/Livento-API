package repository

import (
	"context"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// DeductLots takes amountMS from the spendable lots, oldest expiry first (the same order settlement uses), all or nothing.
// The caller holds the tenant lock. A lot that settlement overdrew (negative) is never a source.
func (t *liveCreditTx) DeductLots(ctx context.Context, amountMS int64) error {
	if err := t.ensureLots(ctx); err != nil {
		return err
	}
	now := t.creditNow()
	// The NET spendable balance counts every usable lot, including the negative ones settlement may have created (an overdrawn
	// legacy lot): taking minutes from the positive lots alone would push the balance below zero.
	var net int64
	if err := t.tx.QueryRow(ctx, `SELECT COALESCE(SUM(remaining_ms), 0)::bigint FROM live_credit_lots
 WHERE tenant_id=$1 AND available_at<=$2 AND (expires_at IS NULL OR expires_at>$2)`, t.tenantID, now).Scan(&net); err != nil {
		return err
	}
	if net < amountMS {
		return usecase.ErrLiveCreditInsufficient
	}
	rows, err := t.tx.Query(ctx, `SELECT id::text, remaining_ms FROM live_credit_lots
 WHERE tenant_id=$1 AND remaining_ms>0 AND available_at<=$2 AND (expires_at IS NULL OR expires_at>$2)
 ORDER BY expires_at ASC NULLS LAST, available_at, id FOR UPDATE`, t.tenantID, now)
	if err != nil {
		return err
	}
	type take struct {
		id string
		ms int64
	}
	var takes []take
	need := amountMS
	for rows.Next() && need > 0 {
		var id string
		var remaining int64
		if err := rows.Scan(&id, &remaining); err != nil {
			rows.Close()
			return err
		}
		n := min(remaining, need)
		need -= n
		takes = append(takes, take{id, n})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if need > 0 {
		return usecase.ErrLiveCreditInsufficient
	}
	for _, tk := range takes {
		if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lots SET remaining_ms=remaining_ms-$2 WHERE id=$1::uuid AND tenant_id=$3`, tk.id, tk.ms, t.tenantID); err != nil {
			return err
		}
	}
	return nil
}

func (t *liveCreditTx) AdminLots(ctx context.Context) ([]usecase.LiveCreditAdminLot, error) {
	if err := t.ensureLots(ctx); err != nil {
		return nil, err
	}
	rows, err := t.tx.Query(ctx, `SELECT id::text, grant_key, granted_ms, remaining_ms, available_at, expires_at FROM live_credit_lots
 WHERE tenant_id=$1 ORDER BY available_at DESC, id LIMIT 100`, t.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]usecase.LiveCreditAdminLot, 0)
	for rows.Next() {
		var l usecase.LiveCreditAdminLot
		if err := rows.Scan(&l.ID, &l.SourceKey, &l.GrantedMS, &l.RemainingMS, &l.AvailableAt, &l.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AdminPrepare: the tenant lock first (the one settlement and grants take), then the lots exist; what is read afterwards in this
// transaction cannot be changed by a writer in between.
func (t *liveCreditTx) AdminPrepare(ctx context.Context) error { return t.ensureLots(ctx) }

// AdminTotals: the net spendable balance (negative lots included) and the nearest expiry of a lot that still has minutes, over ALL lots.
func (t *liveCreditTx) AdminTotals(ctx context.Context) (int64, *time.Time, error) {
	var balance int64
	var nearest *time.Time
	err := t.tx.QueryRow(ctx, `SELECT COALESCE(SUM(remaining_ms), 0)::bigint, MIN(expires_at) FILTER (WHERE remaining_ms > 0) FROM live_credit_lots
 WHERE tenant_id=$1 AND available_at<=$2 AND (expires_at IS NULL OR expires_at>$2)`, t.tenantID, t.creditNow()).Scan(&balance, &nearest)
	return balance, nearest, err
}

func (t *liveCreditTx) AdminLedger(ctx context.Context, limit int) ([]usecase.LiveCreditAdminEntry, error) {
	rows, err := t.tx.Query(ctx, `SELECT entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key, created_at
 FROM live_credit_ledger_entries WHERE tenant_id=$1 AND entry_kind <> 'usage' AND amount_ms > 0 ORDER BY created_at DESC, id DESC LIMIT $2`, t.tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]usecase.LiveCreditAdminEntry, 0)
	for rows.Next() {
		var e usecase.LiveCreditAdminEntry
		if err := rows.Scan(&e.Kind, &e.Direction, &e.AmountMS, &e.ReasonCode, &e.ActorID, &e.Key, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
