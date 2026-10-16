package main

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"strings"
	"time"
)

var errCustomerNotFound = errors.New("customer not found")

type businessProfile struct {
	AccountKind      string     `json:"account_kind"`
	OrganizationKind string     `json:"organization_kind"`
	OperatingScale   string     `json:"operating_scale"`
	Provenance       string     `json:"provenance"`
	Version          int64      `json:"version"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

func customerTarget(path string) (string, string, bool) {
	if rest, ok := strings.CutPrefix(path, adminPrefix+"customers/"); ok {
		if id, found := strings.CutSuffix(rest, "/state"); found && id != "" && !strings.Contains(id, "/") {
			return id, "customer-state", true
		}
		if rest != "" && !strings.Contains(rest, "/") {
			return rest, "customer-detail", true
		}
	}
	if rest, ok := strings.CutPrefix(path, adminPrefix+"workspaces/"); ok {
		if id, found := strings.CutSuffix(rest, "/business-profile"); found && id != "" && !strings.Contains(id, "/") {
			return id, "customer-profile", true
		}
	}
	return "", "", false
}

func (h *handler) serveCustomerDetail(w http.ResponseWriter, r *http.Request, subject string, now time.Time) {
	id, _, _ := customerTarget(r.URL.Path)
	if !safeSubject(id) || r.URL.RawQuery != "" {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "customer-detail", Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "customer-detail", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	store, ok := h.repo.(interface {
		CustomerDetail(context.Context, string) (AdminCustomerDetail, error)
	})
	if !ok {
		h.customerFailure(w, r, subject, "customer-detail", 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := store.CustomerDetail(ctx, id)
	if errors.Is(err, errCustomerNotFound) {
		h.customerFailure(w, r, subject, "customer-detail", 404, "PLATFORM_ADMIN_CUSTOMER_UNAVAILABLE")
		return
	}
	if err != nil {
		h.customerFailure(w, r, subject, "customer-detail", 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	activityWindow := window{From: now.Add(-30 * 24 * time.Hour), To: now}
	page := AdminUsersResult{Items: []AdminCustomer{out.Customer}}
	h.enrichUsersWithAnalytics(ctx, &page, businessQuery{From: activityWindow.From, To: activityWindow.To})
	out.Customer = page.Items[0]
	out.Usage = CustomerUsageSummary{Availability: "unknown", Reason: out.Customer.LastActivity.Reason, Window: activityWindow}
	if out.Customer.LastActivity.Availability == "available" {
		active := out.Customer.LastActivity.Value != nil
		out.Usage.Availability = "available"
		out.Usage.ActiveInWindow = &active
		out.Usage.Reason = "verified_product_activity_in_window"
	}
	writeJSON(w, 200, out)
}

func (p *pgRepository) CustomerDetail(ctx context.Context, id string) (AdminCustomerDetail, error) {
	if !safeSubject(id) {
		return AdminCustomerDetail{}, errCustomerNotFound
	}
	now := time.Now().UTC()
	return businessRead(ctx, p, businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 1, CustomerID: id}, func(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminCustomerDetail, error) {
		return adminCustomerDetail(ctx, tx, q)
	})
}

func adminCustomerDetail(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminCustomerDetail, error) {
	out := AdminCustomerDetail{Population: "registered_person", Livestreams: []CustomerLiveSummary{}, Usage: CustomerUsageSummary{Availability: "unknown", Reason: "customer_usage_projection_unavailable"}}
	page, err := adminUsers(ctx, tx, q)
	if err != nil {
		return out, err
	}
	if len(page.Items) != 1 {
		return out, errCustomerNotFound
	}
	out.Customer = page.Items[0]
	out.Payments.Availability, out.Payments.Population = "available", "paying_account_livento_orders_lifetime"
	var revenue float64
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE `+paidEvidence+`),coalesce(sum(r.amount_vnd) FILTER(WHERE `+paidEvidence+`),0)::double precision FROM public.platform_admin_revenue_v1 r WHERE r.user_id=$1::uuid AND r.created_at<=$2`, q.CustomerID, q.To).Scan(&out.Payments.Transactions, &out.Payments.PaidOrders, &revenue)
	if err != nil {
		return out, err
	}
	out.Payments.PaidRevenue = measured(revenue)
	err = tx.QueryRow(ctx, `SELECT account_state_updated_at,inquiries,conversations,feedback FROM public.platform_admin_customer_support_context_v1 WHERE user_id=$1::uuid`, q.CustomerID).Scan(&out.AccountStateUpdatedAt, &out.Support.Inquiries, &out.Support.Conversations, &out.Support.Feedback)
	if err != nil {
		return out, err
	}
	out.Support.Availability = "available"
	out.Support.Cases = unavailableField{"unknown", "support_case_workflow_not_available"}
	ids := []string{}
	for _, workspace := range out.Customer.Workspaces {
		ids = append(ids, workspace.ID)
	}
	rows, err := tx.Query(ctx, `SELECT tenant_id::text,started_sessions,last_started_at FROM public.platform_admin_workspace_context_v1 WHERE tenant_id=ANY($1::uuid[]) ORDER BY tenant_id`, ids)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		item := CustomerLiveSummary{Availability: "available"}
		if err := rows.Scan(&item.TenantID, &item.StartedSessions, &item.LastStartedAt); err != nil {
			return out, err
		}
		out.Livestreams = append(out.Livestreams, item)
	}
	return out, rows.Err()
}
func unknownBusinessProfile() businessProfile {
	return businessProfile{"unknown", "unknown", "unknown", "unknown", 0, nil}
}

type CustomerPaymentSummary struct {
	Availability string             `json:"availability"`
	Population   string             `json:"population"`
	Transactions int64              `json:"transactions"`
	PaidOrders   int64              `json:"paid_orders"`
	PaidRevenue  adminMeasuredValue `json:"paid_revenue_vnd"`
}
type CustomerLiveSummary struct {
	TenantID        string     `json:"tenant_id"`
	Availability    string     `json:"availability"`
	StartedSessions int64      `json:"started_sessions"`
	LastStartedAt   *time.Time `json:"last_started_at"`
}
type CustomerSupportSummary struct {
	Availability  string           `json:"availability"`
	Inquiries     int64            `json:"inquiries"`
	Conversations int64            `json:"conversations"`
	Feedback      int64            `json:"feedback"`
	Cases         unavailableField `json:"cases"`
}
type CustomerUsageSummary struct {
	Availability   string `json:"availability"`
	Reason         string `json:"reason"`
	ActiveInWindow *bool  `json:"active_in_window"`
	Window         window `json:"window"`
}
type AdminCustomerDetail struct {
	Customer              AdminCustomer          `json:"customer"`
	Population            string                 `json:"population"`
	AccountStateUpdatedAt time.Time              `json:"account_state_updated_at"`
	Payments              CustomerPaymentSummary `json:"payments"`
	Livestreams           []CustomerLiveSummary  `json:"livestreams"`
	Usage                 CustomerUsageSummary   `json:"usage"`
	Support               CustomerSupportSummary `json:"support"`
}
