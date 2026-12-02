package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recent payment orders, newest first, for the operator question "who paid, and is anything stuck". Only
// facts already exposed by the reviewed views: no provider reference, checkout URL or grant key, and the
// customer appears only as a masked email: no customer id, so analytics-only operators cannot correlate orders by person.

var (
	revenueOrderStatuses = map[string]bool{"": true, "paid": true, "pending": true, "failed": true, "cancelled": true, "expired": true}
	revenueOrderGrants   = map[string]bool{"": true, "none": true, "pending": true, "granted": true, "failed": true}
)

type AdminRevenueOrder struct {
	OrderID           string     `json:"order_id"`
	CreatedAt         time.Time  `json:"created_at"`
	PaidAt            *time.Time `json:"paid_at"`
	Status            string     `json:"status"`
	AmountVND         float64    `json:"amount_vnd"`
	Currency          string     `json:"currency"`
	Provider          string     `json:"provider"`
	PlanCode          string     `json:"plan_code"`
	ProductKind       string     `json:"product_kind"`
	CreditGrantStatus string     `json:"credit_grant_status"`
	RefundState       *string    `json:"refund_state"`
	RefundAmountVND   *float64   `json:"refund_amount_vnd"`
	PaidAfterExpiry   bool       `json:"paid_after_expiry"`
	MerchantID        string     `json:"merchant_id"`
	WorkspaceName     *string    `json:"workspace_name"`
	CustomerEmail     *string    `json:"customer_email_masked"`
}

type AdminRevenueOrdersResult struct {
	Window      window              `json:"window"`
	TimeBasis   string              `json:"time_basis,omitempty"`
	Items       []AdminRevenueOrder `json:"items"`
	Total       int64               `json:"total"`
	Limit       int                 `json:"limit"`
	Offset      int                 `json:"offset"`
	OrderStatus string              `json:"order_status"`
	CreditGrant string              `json:"credit_grant"`
	PlanCode    string              `json:"plan_code"`
	ProductKind string              `json:"product_kind"`
	TimeZone    string              `json:"time_zone"`
	ObservedAt  time.Time           `json:"observed_at"`
}

type revenueOrdersReader interface {
	AdminRevenueOrders(context.Context, businessQuery) (AdminRevenueOrdersResult, error)
}

func (p *pgRepository) AdminRevenueOrders(c context.Context, q businessQuery) (AdminRevenueOrdersResult, error) {
	return businessRead(c, p, q, adminRevenueOrders)
}

const revenueOrdersBase = ` FROM public.platform_admin_revenue_v1 r
 WHERE %s AND ($3='' OR r.status=$3) AND ($4='' OR r.credit_grant_status=$4)
 AND ($5='' OR r.plan_code=$5) AND ($6='' OR r.product_kind=$6)
 AND (NULLIF($7,'') IS NULL OR r.order_id=NULLIF($7,'')::uuid) `

func adminRevenueOrders(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminRevenueOrdersResult, error) {
	windowFilter, sortColumn := `r.created_at >= $1 AND r.created_at < $2`, `r.created_at`
	if q.TimeBasis == "paid_at" {
		windowFilter, sortColumn = paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`, `r.paid_at`
	}
	base := fmt.Sprintf(revenueOrdersBase, windowFilter)
	out := AdminRevenueOrdersResult{Window: window{q.From, q.To}, Items: []AdminRevenueOrder{}, Limit: q.Limit, Offset: q.Offset,
		OrderStatus: q.OrderStatus, CreditGrant: q.CreditGrant, PlanCode: q.PlanCode, ProductKind: q.ProductKind, TimeZone: businessTimeZone, ObservedAt: businessObservedAt(q)}
	if err := tx.QueryRow(ctx, `SELECT count(*)`+base, q.From, q.To, q.OrderStatus, q.CreditGrant, q.PlanCode, q.ProductKind, q.OrderID).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT r.order_id::text, r.created_at, r.paid_at, r.status, r.amount_vnd::double precision, r.currency, r.provider,
 r.plan_code, r.product_kind, r.credit_grant_status, r.refund_state, r.refund_amount_vnd::double precision, r.paid_after_expiry, r.merchant_id::text,
 (SELECT m.workspace_name FROM public.platform_admin_customer_memberships_v1 m WHERE m.user_id=r.user_id AND m.tenant_id=r.merchant_id LIMIT 1),
 (SELECT c.email_masked FROM public.platform_admin_customers_v1 c WHERE c.user_id=r.user_id)`+base+`
 ORDER BY `+sortColumn+` DESC, r.order_id DESC LIMIT $8 OFFSET $9`, q.From, q.To, q.OrderStatus, q.CreditGrant, q.PlanCode, q.ProductKind, q.OrderID, q.Limit, q.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var o AdminRevenueOrder
		if err := rows.Scan(&o.OrderID, &o.CreatedAt, &o.PaidAt, &o.Status, &o.AmountVND, &o.Currency, &o.Provider, &o.PlanCode, &o.ProductKind,
			&o.CreditGrantStatus, &o.RefundState, &o.RefundAmountVND, &o.PaidAfterExpiry, &o.MerchantID, &o.WorkspaceName, &o.CustomerEmail); err != nil {
			return out, err
		}
		out.Items = append(out.Items, o)
	}
	return out, rows.Err()
}
