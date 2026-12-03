package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// All A3 entrypoints validate even programmatic callers and take one consistent snapshot.
func businessRead[T any](ctx context.Context, p *pgRepository, q businessQuery, read func(context.Context, pgx.Tx, businessQuery) (T, error)) (out T, err error) {
	if err = validateBusinessQuery(q); err != nil {
		return
	}
	q.From, q.To = q.From.UTC(), q.To.UTC()
	q.ObservedAt = businessObservedAt(q)
	if q.To.After(time.Now().UTC().Add(time.Minute)) {
		return out, errors.New("future business window")
	}
	tx, err := p.read.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	out, err = read(ctx, tx, q)
	if err != nil {
		return
	}
	err = tx.Commit(ctx)
	return
}
func (p *pgRepository) AdminOverview(c context.Context, q businessQuery) (AdminOverviewResult, error) {
	return businessRead(c, p, q, adminOverview)
}
func (p *pgRepository) AdminUsers(c context.Context, q businessQuery) (AdminUsersResult, error) {
	return businessRead(c, p, q, adminUsers)
}
func (p *pgRepository) AdminRevenue(c context.Context, q businessQuery) (AdminRevenueResult, error) {
	return businessRead(c, p, q, adminRevenue)
}
func (p *pgRepository) AdminMerchants(c context.Context, q businessQuery) (AdminMerchantsResult, error) {
	return businessRead(c, p, q, adminMerchants)
}
func (p *pgRepository) AdminAuditSecurity(c context.Context, q businessQuery) (AdminAuditSecurityResult, error) {
	return businessRead(c, p, q, adminAuditSecurity)
}

const customerIdentityFilter = ` FROM public.platform_admin_customers_v1 c WHERE c.signup_at < $2
 AND ($3='' OR lower(btrim(coalesce(c.full_name,''))) LIKE split_part($3, E'\x01', 1) ESCAPE '\' OR public.platform_admin_email_contains(c.user_id, nullif(split_part($3, E'\x01', 2), '')))
 AND ($4='' OR c.is_active=($4='active')) `

const customerFilter = customerIdentityFilter + `
 AND ($5='' OR EXISTS(SELECT 1 FROM jsonb_array_elements(c.current_subscriptions) s WHERE s->>'plan_code'=$5 AND s->>'status'='active')) `

// EXISTS preserves the registered-person population. All supplied predicates
// must match the same workspace profile; unknown never implies an inferred kind.
const customerClassificationFilter = ` AND (
 ($6='' AND $7='' AND $8='') OR EXISTS (
 SELECT 1 FROM public.platform_admin_customer_memberships_v1 cm JOIN public.platform_admin_business_profiles_v1 bp ON bp.tenant_id=cm.tenant_id
 WHERE cm.user_id=c.user_id AND cm.joined_at<$2 AND ($6='' OR bp.account_kind=$6) AND ($7='' OR bp.organization_kind=$7) AND ($8='' OR bp.operating_scale=$8))
 OR ($6 IN ('','unknown') AND $7 IN ('','unknown') AND $8 IN ('','unknown') AND NOT EXISTS (SELECT 1 FROM public.platform_admin_customer_memberships_v1 cm WHERE cm.user_id=c.user_id AND cm.joined_at<$2))) `

// Workspace queries must match the subscription of the workspace being counted.
const workspaceCustomerFilter = customerIdentityFilter + `
 AND ($5='' OR EXISTS(SELECT 1 FROM jsonb_array_elements(c.current_subscriptions) s WHERE s->>'tenant_id'=w.merchant_id::text AND s->>'plan_code'=$5 AND s->>'status'='active')) `

// dropControl removes every control character (the packing delimiter included) from a typed search.
func dropControl(r rune) rune {
	if unicode.IsControl(r) {
		return -1
	}
	return r
}

func customerArgs(q businessQuery) []any {
	search := ""
	// The delimiter and blank input can never reach the packed argument: a blank search is no search at all.
	if term := strings.TrimSpace(strings.Map(dropControl, q.Search)); term != "" {
		// Name search is a pattern over the name; the email part is matched inside the database by a boolean
		// function (the reader cannot read addresses). Both travel in one argument, split on \x01.
		search = businessSearchPattern(term) + "\x01" + term
	}
	return []any{q.From, q.To, search, q.State, q.Plan}
}
func adminUsers(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminUsersResult, error) {
	out := AdminUsersResult{Items: []AdminCustomer{}, Limit: q.Limit, Offset: q.Offset}
	args := append(customerArgs(q), q.AccountKind, q.OrganizationKind, q.OperatingScale, q.CustomerID)
	// A typed search looks through every customer who signed up before the window ends, not only the ones inside it.
	filter := customerFilter + customerClassificationFilter + ` AND (($9='' AND ($3<>'' OR c.signup_at >= $1)) OR c.user_id::text=$9)`
	err := tx.QueryRow(ctx, `SELECT count(*)`+filter, args...).Scan(&out.Total)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT c.user_id::text,c.full_name,c.email_masked,c.is_active,c.signup_at,c.phone_masked,c.phone_verified_at,c.survey_email_consent,c.survey_phone_consent,c.consent_updated_at,c.last_paid_at`+filter+` ORDER BY c.signup_at DESC,c.user_id LIMIT $10 OFFSET $11`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		u := AdminCustomer{Workspaces: []CustomerWorkspace{}, LastActivity: adminTimestampValue{Availability: "unknown", Reason: "verified_product_activity_unavailable"}, AuthProvider: unavailableField{"unknown", "reviewed non-secret auth provider producer unavailable"}}
		if err := rows.Scan(&u.ID, &u.Name, &u.EmailMasked, &u.Active, &u.SignupAt, &u.PhoneMasked, &u.PhoneVerifiedAt, &u.EmailConsent, &u.PhoneConsent, &u.ConsentUpdatedAt, &u.LastPaidAt); err != nil {
			rows.Close()
			return out, err
		}
		// The database hands over masked forms only: this reader cannot see the raw values.
		out.Items = append(out.Items, u)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(out.Items) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(out.Items))
	customers := make(map[string]*AdminCustomer, len(out.Items))
	for i := range out.Items {
		ids = append(ids, out.Items[i].ID)
		customers[out.Items[i].ID] = &out.Items[i]
	}
	// Two bounded batch reads for the entire page, instead of two DB round trips
	// per customer. LATERAL keeps each customer's 100-row + has-more cap intact.
	rows, err = tx.Query(ctx, `SELECT ids.user_id::text,m.tenant_id::text,m.workspace_name,m.role,m.joined_at,p.account_kind,p.organization_kind,p.operating_scale,p.provenance,p.version,p.updated_at
	 FROM unnest($1::uuid[]) AS ids(user_id) CROSS JOIN LATERAL (
	 SELECT tenant_id,workspace_name,role,joined_at FROM public.platform_admin_customer_memberships_v1
	 WHERE user_id=ids.user_id AND joined_at<$2 ORDER BY tenant_id LIMIT 101
	 ) m JOIN public.platform_admin_business_profiles_v1 p ON p.tenant_id=m.tenant_id ORDER BY ids.user_id,m.tenant_id`, ids, q.To)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		w := CustomerWorkspace{Subscriptions: []CustomerSubscription{}, BusinessProfile: unknownBusinessProfile()}
		if err := rows.Scan(&id, &w.ID, &w.Name, &w.Role, &w.JoinedAt, &w.BusinessProfile.AccountKind, &w.BusinessProfile.OrganizationKind, &w.BusinessProfile.OperatingScale, &w.BusinessProfile.Provenance, &w.BusinessProfile.Version, &w.BusinessProfile.UpdatedAt); err != nil {
			rows.Close()
			return out, err
		}
		u, ok := customers[id]
		if !ok {
			rows.Close()
			return out, errors.New("unexpected customer membership identity")
		}
		if len(u.Workspaces) == 100 {
			u.WorkspacesHasMore = true
		} else {
			u.Workspaces = append(u.Workspaces, w)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, `SELECT c.user_id::text,s.item FROM public.platform_admin_customers_v1 c
	 CROSS JOIN LATERAL (SELECT item,n FROM jsonb_array_elements(c.current_subscriptions) WITH ORDINALITY AS subs(item,n) ORDER BY n LIMIT 101) s
	 WHERE c.user_id=ANY($1::uuid[]) ORDER BY c.user_id,s.n`, ids)
	if err != nil {
		return out, err
	}
	subscriptionCounts := make(map[string]int, len(ids))
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return out, err
		}
		u, ok := customers[id]
		if !ok {
			rows.Close()
			return out, errors.New("unexpected customer subscription identity")
		}
		subscriptionCounts[id]++
		if subscriptionCounts[id] > 100 {
			u.SubscriptionsHasMore = true
			continue
		}
		var subscription CustomerSubscription
		if err := json.Unmarshal(raw, &subscription); err != nil {
			rows.Close()
			return out, err
		}
		for j := range u.Workspaces {
			if u.Workspaces[j].ID == subscription.TenantID {
				u.Workspaces[j].Subscriptions = append(u.Workspaces[j].Subscriptions, subscription)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	return out, nil
}

// CustomerContact reads exactly one contact channel of one customer through the
// SECURITY DEFINER reveal function on the audit connection. No other column,
// credential or token is selected.
func (p *pgRepository) CustomerContact(ctx context.Context, disclosureID, customerID, field string) (string, bool, error) {
	if (field != "email" && field != "phone") || !safeSubject(customerID) || !safeSubject(disclosureID) {
		return "", false, errors.New("unsupported contact field")
	}
	if p.audit == nil {
		return "", false, errors.New("disclosure audit unavailable")
	}
	var value *string
	// Only the audit login may call this, and only with fresh 'authorized' evidence for this exact customer
	// and channel (migration 76); the reader role has no raw contact column at all.
	err := p.audit.QueryRow(ctx, `SELECT public.platform_admin_reveal_contact($1::uuid,$2::uuid,$3)`, disclosureID, customerID, field).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && value == nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return *value, true, nil
}

func adminOverview(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminOverviewResult, error) {
	q.ObservedAt = businessObservedAt(q)
	out := AdminOverviewResult{Window: window{q.From, q.To}, Bucket: q.Bucket, TimeZone: businessTimeZone, ObservedAt: q.ObservedAt, AccountStateSemantics: "current_account_flags_not_product_activity_or_historical_account_state", SignupSeries: []AdminSignupBucket{}}
	args := customerArgs(q)
	err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE c.signup_at >= $1),count(*) FILTER(WHERE c.is_active),count(*) FILTER(WHERE NOT c.is_active),
 count(*) FILTER(WHERE EXISTS(SELECT 1 FROM public.platform_admin_customer_memberships_v1 m WHERE m.user_id=c.user_id AND m.joined_at<$2)),
 count(*) FILTER(WHERE c.has_phone),count(*) FILTER(WHERE c.has_email AND c.survey_email_consent='opted_in'),count(*) FILTER(WHERE c.has_phone AND c.phone_verified_at IS NOT NULL AND c.survey_phone_consent='opted_in')`+customerFilter, args...).Scan(&out.RegisteredUsers, &out.NewUsers, &out.ActiveUsers, &out.InactiveUsers, &out.CustomersWithWorkspace, &out.CustomersWithPhone, &out.SurveyEmailEligible, &out.SurveyPhoneEligible)
	if err != nil {
		return out, err
	}
	const workspaceFilter = ` FROM public.platform_admin_business_cohorts_v1 w WHERE w.cohort_at < $2
 AND (($3='' AND $4='' AND $5='') OR EXISTS(SELECT 1 FROM public.platform_admin_customer_memberships_v1 m WHERE m.tenant_id=w.merchant_id AND m.joined_at<$2 AND m.user_id IN (SELECT c.user_id` + workspaceCustomerFilter + `)))`
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE w.cohort_at >= $1)`+workspaceFilter, args...).Scan(&out.TotalWorkspaces, &out.NewWorkspaces)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT date_trunc($6,c.signup_at AT TIME ZONE 'Asia/Ho_Chi_Minh') AT TIME ZONE 'Asia/Ho_Chi_Minh',count(*)`+customerFilter+` AND c.signup_at >= $1 GROUP BY 1 ORDER BY 1 LIMIT 367`, append(args, q.Bucket)...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var b AdminSignupBucket
		if err := rows.Scan(&b.At, &b.Users); err != nil {
			rows.Close()
			return out, err
		}
		b.At = inBusinessZone(b.At)
		out.SignupSeries = append(out.SignupSeries, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	out.SignupPaymentFunnel, err = readSignupPayment(ctx, tx, q)
	if err != nil {
		return out, err
	}
	var live float64
	if err = tx.QueryRow(ctx, `SELECT coalesce(sum(value),0) FROM public.platform_admin_snapshot_v1 WHERE metric_id='live_sessions_now'`).Scan(&live); err != nil {
		return out, err
	}
	out.LiveSessionsNow = adminMeasuredValue{Availability: "available", Reason: "business_status_snapshot_not_provider_health", Value: &live}
	return out, nil
}

const revenuePlanFilter = ` AND ($3='' OR r.plan_code=$3) AND ($4='' OR r.product_kind=$4) `
const paidEvidence = ` r.status='paid' AND r.paid_at IS NOT NULL AND isfinite(r.paid_at) AND r.paid_at >= r.created_at AND r.amount_vnd>=1000 AND r.currency='VND' `

func adminRevenue(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminRevenueResult, error) {
	out := AdminRevenueResult{Window: window{q.From, q.To}, Series: []AdminRevenueBucket{}, ByPlan: []AdminRevenueGroup{}, ByMerchant: []AdminRevenueGroup{}, ByProvider: []AdminRevenueGroup{}, ByKind: []AdminRevenueGroup{}, Limit: q.Limit, Offset: q.Offset, MRR: unknownValue("recurring billing semantics unverified"), ARR: unknownValue("recurring billing semantics unverified"), Refunds: unknownValue("refund producer unavailable")}
	out.Bucket, out.TimeZone, out.ObservedAt = q.Bucket, businessTimeZone, businessObservedAt(q)
	out.StatusSemantics = "current_recorded_status_of_orders_created_in_window_not_historical_status_or_provider_attempts"
	out.PreviousPeriod.Window = window{q.From.Add(-q.To.Sub(q.From)), q.From}
	if q.Search != "" || q.State != "" {
		return out, errors.New("revenue accepts only plan filter")
	}
	args := []any{q.From, q.To, q.Plan, q.ProductKind}
	err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE r.status='pending'),count(*) FILTER(WHERE r.status='failed'),count(*) FILTER(WHERE r.status='cancelled'),count(*) FILTER(WHERE r.status='expired') FROM public.platform_admin_revenue_v1 r WHERE r.created_at >= $1 AND r.created_at < $2`+revenuePlanFilter, args...).Scan(&out.Transactions, &out.Pending, &out.Failed, &out.Cancelled, &out.Expired)
	if err != nil {
		return out, err
	}
	// Operations use creation time, unlike paid revenue's paid-time cohort.
	// A settled order and a paid order are never an unsettled backlog entry.
	err = tx.QueryRow(ctx, `SELECT
 count(*) FILTER(WHERE r.settled_at IS NULL AND r.status IN ('pending','failed','cancelled','expired')),
 count(*) FILTER(WHERE r.credit_grant_status='pending'),
 count(*) FILTER(WHERE r.credit_grant_status='failed'),
 count(*) FILTER(WHERE r.paid_after_expiry AND `+paidEvidence+`),
 count(*) FILTER(WHERE r.last_reconciled_at IS NOT NULL)
 FROM public.platform_admin_revenue_v1 r WHERE r.created_at >= $1 AND r.created_at < $2`+revenuePlanFilter, args...).Scan(
		&out.PaymentOperations.UnsettledOrders, &out.PaymentOperations.CreditGrantPending,
		&out.PaymentOperations.CreditGrantFailed, &out.PaymentOperations.PaidAfterExpiry, &out.PaymentOperations.ReconciledOrders)
	if err != nil {
		return out, err
	}
	var amount float64
	err = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(r.amount_vnd),0)::double precision FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter, args...).Scan(&out.PaidCount, &amount)
	if err != nil {
		return out, err
	}
	// Manual refunds (migration 000104) of the orders paid in this window; a refund counts once its clawback finished.
	var refunded float64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(r.refund_amount_vnd),0)::double precision FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.refund_state = 'refunded' AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter, args...).Scan(&refunded)
	if err != nil {
		return out, err
	}
	out.Refunds = measured(refunded)
	var cohortPaid, firstPayers int64
	err = tx.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.created_at >= $1 AND r.created_at < $2 AND r.paid_at < $2`+revenuePlanFilter, args...).Scan(&cohortPaid)
	if err != nil {
		return out, err
	}
	// Select each customer's first EVER valid order before applying window/plan.
	// Tied timestamps use order_id for deterministic single-customer attribution.
	err = tx.QueryRow(ctx, `WITH candidate_payers AS (
	 SELECT DISTINCT r.user_id FROM public.platform_admin_revenue_v1 r
	 WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter+`
	), first_paid AS (
	 SELECT DISTINCT ON (r.user_id) r.user_id,r.plan_code,r.product_kind,r.paid_at
	 FROM public.platform_admin_revenue_v1 r JOIN candidate_payers c ON c.user_id=r.user_id
	 WHERE `+paidEvidence+` AND r.paid_at < $2
	 ORDER BY r.user_id,r.paid_at,r.order_id
	) SELECT count(*) FROM first_paid r WHERE r.paid_at >= $1`+revenuePlanFilter, args...).Scan(&firstPayers)
	if err != nil {
		return out, err
	}
	var previous float64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(r.amount_vnd),0)::double precision FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter, out.PreviousPeriod.Window.From, q.From, q.Plan, q.ProductKind).Scan(&previous)
	if err != nil {
		return out, err
	}
	finalizeRevenue(&out, amount, cohortPaid, firstPayers, previous)
	rows, err := tx.Query(ctx, `SELECT date_trunc($5,r.paid_at AT TIME ZONE 'Asia/Ho_Chi_Minh') AT TIME ZONE 'Asia/Ho_Chi_Minh',count(*),sum(r.amount_vnd)::double precision FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter+` GROUP BY 1 ORDER BY 1 LIMIT 367`, append(args, q.Bucket)...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var b AdminRevenueBucket
		if err := rows.Scan(&b.At, &b.PaidCount, &b.RevenueVND); err != nil {
			rows.Close()
			return out, err
		}
		b.At = inBusinessZone(b.At)
		out.Series = append(out.Series, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	// The selected identifier is a constant from this fixed list, never caller input.
	for _, group := range []struct {
		column string
		label  string
		target *[]AdminRevenueGroup
	}{{"r.plan_id", "max(r.plan_code)", &out.ByPlan}, {"r.merchant_id", "NULL::text", &out.ByMerchant}, {"r.provider", "NULL::text", &out.ByProvider}, {"r.product_kind", "NULL::text", &out.ByKind}} {
		rows, err = tx.Query(ctx, `SELECT `+group.column+`::text,count(*),sum(r.amount_vnd)::double precision,`+group.label+` FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2`+revenuePlanFilter+` GROUP BY 1 ORDER BY 3 DESC,1 LIMIT $5 OFFSET $6`, append(args, q.Limit, q.Offset)...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var b AdminRevenueGroup
			if err := rows.Scan(&b.ID, &b.PaidCount, &b.RevenueVND, &b.Label); err != nil {
				rows.Close()
				return out, err
			}
			*group.target = append(*group.target, b)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
func adminMerchants(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminMerchantsResult, error) {
	out := AdminMerchantsResult{Items: []AdminMerchant{}, Limit: q.Limit, Offset: q.Offset}
	args := customerArgs(q)
	// The cohort view includes empty workspaces; names remain null when no safe membership supplies them.
	const merchantBase = ` FROM public.platform_admin_business_cohorts_v1 w WHERE w.cohort_at >= $1 AND w.cohort_at < $2
 AND (($3='' AND $4='' AND $5='') OR EXISTS(SELECT 1 FROM public.platform_admin_customer_memberships_v1 m WHERE m.tenant_id=w.merchant_id AND m.joined_at<$2 AND m.user_id IN (SELECT c.user_id` + workspaceCustomerFilter + `))) `
	err := tx.QueryRow(ctx, `SELECT count(*)`+merchantBase, args...).Scan(&out.Total)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT w.merchant_id::text,w.cohort_at,
 (SELECT min(m.workspace_name) FROM public.platform_admin_customer_memberships_v1 m WHERE m.tenant_id=w.merchant_id AND m.joined_at<$2),
 (SELECT count(DISTINCT m.user_id) FROM public.platform_admin_customer_memberships_v1 m WHERE m.tenant_id=w.merchant_id AND m.joined_at<$2)`+merchantBase+` ORDER BY w.cohort_at DESC,w.merchant_id LIMIT $6 OFFSET $7`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var m AdminMerchant
		if err := rows.Scan(&m.ID, &m.CreatedAt, &m.Name, &m.Customers); err != nil {
			return out, err
		}
		out.Items = append(out.Items, m)
	}
	return out, rows.Err()
}
func adminAuditSecurity(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminAuditSecurityResult, error) {
	out := AdminAuditSecurityResult{Items: []AdminAuditAggregate{}, Limit: q.Limit, Offset: q.Offset}
	if q.Search != "" || q.State != "" || q.Plan != "" {
		return out, errors.New("audit filters unavailable")
	}
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(event_count),0)::bigint,max(recorded_at) FROM public.platform_admin_audit_summary_v1 WHERE recorded_at >= $1 AND recorded_at < $2`, q.From, q.To).Scan(&out.TotalEvents, &out.LastRecordedAt)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT route,outcome,sum(event_count)::bigint,max(recorded_at) FROM public.platform_admin_audit_summary_v1 WHERE recorded_at >= $1 AND recorded_at < $2 GROUP BY route,outcome ORDER BY route,outcome LIMIT $3 OFFSET $4`, q.From, q.To, q.Limit, q.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var a AdminAuditAggregate
		if err := rows.Scan(&a.Route, &a.Outcome, &a.Events, &a.LastRecordedAt); err != nil {
			return out, err
		}
		out.Items = append(out.Items, a)
	}
	return out, rows.Err()
}
