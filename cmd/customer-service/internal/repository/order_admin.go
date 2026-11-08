package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

var _ domain.OrderAdminStore = (*PostgresRepository)(nil)

const refundColumns = `r.order_id::text, r.tenant_id::text, COALESCE(o.grant_key, ''), r.state, r.amount_vnd, r.reason, r.operator, r.provider_reference,
	r.minutes_granted_ms, r.minutes_recovered_ms, r.photo_units_granted, r.photo_units_recovered, r.video_units_granted, r.video_units_recovered, r.requested_at, r.completed_at`

func scanRefund(row pgx.Row) (domain.OrderRefund, error) {
	var f domain.OrderRefund
	err := row.Scan(&f.OrderID, &f.TenantID, &f.GrantKey, &f.State, &f.AmountVND, &f.Reason, &f.Operator, &f.ProviderReference,
		&f.MinutesGrantedMS, &f.MinutesRecoveredMS, &f.PhotoGranted, &f.PhotoRecovered, &f.VideoGranted, &f.VideoRecovered, &f.RequestedAt, &f.CompletedAt)
	return f, err
}

func (r *PostgresRepository) AdminCancelOrder(ctx context.Context, orderID, operator, reason string) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var status string
	var settled bool
	err = tx.QueryRow(ctx, `SELECT status, settled_at IS NOT NULL FROM payment_orders WHERE id = $1::uuid FOR UPDATE`, orderID).Scan(&status, &settled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, domain.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch {
	case status == "pending" && !settled:
		if _, err := tx.Exec(ctx, `UPDATE payment_orders SET status = 'cancelled', updated_at = CURRENT_TIMESTAMP WHERE id = $1::uuid`, orderID); err != nil {
			return false, err
		}
		if err := insertOrderEvent(ctx, tx, orderID, operator, "cancelled_by_operator", reason); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	case status == "cancelled":
		var byOperator bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_order_events WHERE order_id = $1::uuid AND event = 'cancelled_by_operator')`, orderID).Scan(&byOperator); err != nil {
			return false, err
		}
		if byOperator {
			return true, nil
		}
	}
	return false, &domain.OrderStateError{Code: "ORDER_NOT_PENDING"}
}

func (r *PostgresRepository) AdminBeginRefund(ctx context.Context, in domain.OrderRefundInput) (domain.OrderRefund, bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.OrderRefund{}, false, err
	}
	defer tx.Rollback(ctx)
	var tenant, status, grantStatus, grantKey string
	var amount, grantMS int64
	var photo, video int
	err = tx.QueryRow(ctx, `SELECT tenant_id::text, status, amount_vnd, credit_grant_status, credit_grant_ms, photo_units_granted, video_units_granted, COALESCE(grant_key, '')
		FROM payment_orders WHERE id = $1::uuid FOR UPDATE`, in.OrderID).Scan(&tenant, &status, &amount, &grantStatus, &grantMS, &photo, &video, &grantKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderRefund{}, false, domain.ErrNotFound
	}
	if err != nil {
		return domain.OrderRefund{}, false, err
	}
	// The order row lock serializes concurrent commands for the same order: the second one finds the first one's row.
	existing, err := scanRefund(tx.QueryRow(ctx, `SELECT `+refundColumns+` FROM payment_order_refunds r JOIN payment_orders o ON o.id = r.order_id WHERE r.order_id = $1::uuid`, in.OrderID))
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderRefund{}, false, err
	}
	if status != "paid" {
		return domain.OrderRefund{}, false, &domain.OrderStateError{Code: "ORDER_NOT_PAID"}
	}
	// A grant that is still queued or parked could land after the clawback: the operator resolves it first.
	if grantStatus != "none" && grantStatus != "granted" {
		return domain.OrderRefund{}, false, &domain.OrderStateError{Code: "ORDER_GRANT_UNSETTLED"}
	}
	if in.AmountVND != amount {
		return domain.OrderRefund{}, false, domain.ErrRefundAmount
	}
	var minutes, photoUnits, videoUnits int64
	if grantStatus == "granted" {
		minutes, photoUnits, videoUnits = grantMS, int64(photo), int64(video)
	}
	var ref any
	if in.ProviderReference != "" {
		ref = in.ProviderReference
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_order_refunds (order_id, tenant_id, amount_vnd, reason, operator, provider_reference, state, minutes_granted_ms, photo_units_granted, video_units_granted)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, 'pending', $7, $8, $9)`, in.OrderID, tenant, in.AmountVND, in.Reason, in.Operator, ref, minutes, photoUnits, videoUnits); err != nil {
		return domain.OrderRefund{}, false, err
	}
	if err := insertOrderEvent(ctx, tx, in.OrderID, in.Operator, "refund_requested", fmt.Sprintf("amount_vnd=%d", in.AmountVND)); err != nil {
		return domain.OrderRefund{}, false, err
	}
	created, err := scanRefund(tx.QueryRow(ctx, `SELECT `+refundColumns+` FROM payment_order_refunds r JOIN payment_orders o ON o.id = r.order_id WHERE r.order_id = $1::uuid`, in.OrderID))
	if err != nil {
		return domain.OrderRefund{}, false, err
	}
	return created, false, tx.Commit(ctx)
}

func (r *PostgresRepository) AdminFinishRefund(ctx context.Context, orderID string, minutesRecoveredMS, photoRecovered, videoRecovered int64) (domain.OrderRefund, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return domain.OrderRefund{}, err
	}
	defer tx.Rollback(ctx)
	var operator string
	var granted, grantedPhoto, grantedVideo int64
	err = tx.QueryRow(ctx, `SELECT operator, minutes_granted_ms, photo_units_granted, video_units_granted FROM payment_order_refunds WHERE order_id = $1::uuid FOR UPDATE`, orderID).Scan(&operator, &granted, &grantedPhoto, &grantedVideo)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderRefund{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.OrderRefund{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE payment_order_refunds SET minutes_recovered_ms = $2, photo_units_recovered = $3, video_units_recovered = $4, completed_at = CURRENT_TIMESTAMP,
		state = 'refunded'
		WHERE order_id = $1::uuid AND state = 'pending'`, orderID, min(max(minutesRecoveredMS, 0), granted), min(max(photoRecovered, 0), grantedPhoto), min(max(videoRecovered, 0), grantedVideo))
	if err != nil {
		return domain.OrderRefund{}, err
	}
	if tag.RowsAffected() == 1 {
		detail := fmt.Sprintf("minutes_ms %d/%d photo_units %d/%d video_units %d/%d", min(max(minutesRecoveredMS, 0), granted), granted, min(max(photoRecovered, 0), grantedPhoto), grantedPhoto, min(max(videoRecovered, 0), grantedVideo), grantedVideo)
		if err := insertOrderEvent(ctx, tx, orderID, operator, "refunded", detail); err != nil {
			return domain.OrderRefund{}, err
		}
	}
	out, err := scanRefund(tx.QueryRow(ctx, `SELECT `+refundColumns+` FROM payment_order_refunds r JOIN payment_orders o ON o.id = r.order_id WHERE r.order_id = $1::uuid`, orderID))
	if err != nil {
		return domain.OrderRefund{}, err
	}
	return out, tx.Commit(ctx)
}
