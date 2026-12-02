package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepository struct{ read, audit, settings, commands, avatars, credentials, plans *pgxpool.Pool }

var safeViews = []string{
	"platform_admin_events_v1", "platform_admin_snapshot_v1", "platform_admin_merchants_v1",
	"platform_admin_business_cohorts_v1", "platform_admin_business_lives_v1", "platform_admin_business_credits_v1",
	"platform_admin_business_executions_v1",
	"platform_admin_business_credit_lots_v1",
	"platform_admin_customers_v1", "platform_admin_customer_memberships_v1", "platform_admin_revenue_v1",
	"platform_admin_revenue_by_plan_v1", "platform_admin_revenue_by_merchant_v1", "platform_admin_growth_v1",
	"platform_admin_audit_summary_v1", platformAdminFeedbackView, platformAdminSurveyEligibleView,
	"platform_admin_business_profiles_v1", "platform_admin_workspace_context_v1", "platform_admin_customer_support_context_v1",
	"platform_admin_support_cases_v1", "platform_admin_support_events_v1",
	"platform_admin_email_outbox_v1",
	"platform_admin_session_costs_v1",
	"platform_admin_audit_rows_v1",
	"platform_admin_unit_sales_v1", "platform_admin_unit_usage_v1",
	// OC3 finance foundation (migration 000121): masked read models only; no payer names, evidence bytes or PDFs.
	"platform_admin_finance_movements_v1", "platform_admin_finance_claims_v1", "platform_admin_finance_review_items_v1",
	"platform_admin_finance_receipts_v1", "platform_admin_finance_tenant_classes_v1",
}

func validateRole(ctx context.Context, p *pgxpool.Pool, kind string) error {
	// Verify effective privileges, including PUBLIC, column grants, membership
	// and SECURITY DEFINER escape hatches; a role name alone is not evidence.
	var safe bool
	err := p.QueryRow(ctx, `
WITH role AS (SELECT oid, rolname, rolsuper, rolbypassrls, rolcreaterole, rolcreatedb, rolreplication FROM pg_roles WHERE rolname=current_user),
expected AS (SELECT 'platform_admin_' || $1 || '_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16) AS name)
SELECT NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication)
AND current_user = session_user
AND pg_has_role(current_user,(SELECT name FROM expected),'USAGE')
AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid AND x.rolname<>(SELECT name FROM expected) AND pg_has_role(current_user,x.oid,'MEMBER'))
AND NOT has_schema_privilege(current_user,'public','CREATE')
AND NOT has_database_privilege(current_user,current_database(),'CREATE')
AND NOT EXISTS (
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname='public' AND c.relkind IN ('r','v','m','p','f','S') AND (
        c.relowner=r.oid OR
        ($1='read' AND (has_table_privilege(current_user,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
            OR has_any_column_privilege(current_user,c.oid,'INSERT,UPDATE')
            OR (c.relname<>ALL($2::text[]) AND (has_table_privilege(current_user,c.oid,'SELECT') OR has_any_column_privilege(current_user,c.oid,'SELECT')))))
        OR ($1='audit' AND (
            (c.relname<>'platform_admin_sessions' AND (has_table_privilege(current_user,c.oid,'SELECT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
                OR has_any_column_privilege(current_user,c.oid,'SELECT,UPDATE')))
            -- Session table: SELECT/INSERT/DELETE and UPDATE of revoked_at only.
            OR (c.relname='platform_admin_sessions' AND (has_table_privilege(current_user,c.oid,'UPDATE,TRUNCATE,REFERENCES,TRIGGER')
                OR EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped AND a.attname<>'revoked_at'
                    AND has_column_privilege(current_user,c.oid,a.attnum,'UPDATE'))))
            OR (c.relname NOT IN ('platform_admin_audit','platform_admin_sessions','platform_admin_contact_disclosure_audit') AND (has_table_privilege(current_user,c.oid,'INSERT') OR has_any_column_privilege(current_user,c.oid,'INSERT')))))
    )
)
AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='public' AND f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE')
    AND NOT (($1='audit' AND f.oid=to_regprocedure('public.platform_admin_reveal_contact(uuid,uuid,text)'))
        OR ($1='read' AND f.oid=to_regprocedure('public.platform_admin_email_contains(uuid,text)'))))
FROM role r`, kind, safeViews).Scan(&safe)
	if err != nil || !safe {
		return errors.New("platform administrator database role has unsafe privileges")
	}
	if kind == "read" {
		for _, v := range safeViews {
			var granted bool
			if err := p.QueryRow(ctx, `SELECT (CASE WHEN c.relname IN ('platform_admin_customers_v1','platform_admin_feedback_v1','platform_admin_survey_eligible_v1') THEN
    -- Migration 76: the reader sees the masked forms only, never the raw email or phone columns.
    NOT has_table_privilege(current_user,c.oid,'SELECT')
    AND has_column_privilege(current_user,c.oid,'user_id','SELECT') AND has_column_privilege(current_user,c.oid,'email_masked','SELECT')
    AND has_column_privilege(current_user,c.oid,'phone_masked','SELECT')
    AND NOT has_column_privilege(current_user,c.oid,'email','SELECT') AND NOT has_column_privilege(current_user,c.oid,'phone_e164','SELECT')
  ELSE has_table_privilege(current_user,c.oid,'SELECT') END)
AND c.relkind='v' AND coalesce('security_barrier=true'=ANY(c.reloptions),false)
AND o.rolname='platform_admin_view_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
AND NOT (o.rolcanlogin OR o.rolsuper OR o.rolbypassrls OR o.rolcreaterole OR o.rolcreatedb OR o.rolreplication)
AND NOT has_schema_privilege(o.oid,'public','CREATE')
FROM pg_class c JOIN pg_roles o ON o.oid=c.relowner WHERE c.oid=to_regclass($1)`, "public."+v).Scan(&granted); err != nil || !granted {
				return errors.New("restricted security-barrier view SELECT grant required")
			}
		}
	} else {
		var granted bool
		if err := p.QueryRow(ctx, `SELECT has_table_privilege(current_user,'public.platform_admin_audit','INSERT')
AND has_table_privilege(current_user,'public.platform_admin_contact_disclosure_audit','INSERT')`).Scan(&granted); err != nil || !granted {
			return errors.New("append-only audit INSERT grant required")
		}
		// has_table_privilege with a list is true for ANY listed privilege, so each is checked alone.
		if err := p.QueryRow(ctx, `SELECT has_table_privilege(current_user,'public.platform_admin_sessions','SELECT')
AND has_table_privilege(current_user,'public.platform_admin_sessions','INSERT')
AND has_table_privilege(current_user,'public.platform_admin_sessions','DELETE')
AND has_column_privilege(current_user,'public.platform_admin_sessions','revoked_at','UPDATE')`).Scan(&granted); err != nil || !granted {
			return errors.New("platform administrator session grants required")
		}
	}
	return nil
}
func (p *pgRepository) validateRoles(ctx context.Context) error {
	if err := validateRole(ctx, p.read, "read"); err != nil {
		return err
	}
	return validateRole(ctx, p.audit, "audit")
}
func (p *pgRepository) Audit(ctx context.Context, a auditRecord) error {
	var from, to, limit, offset any
	if a.Query != nil {
		from, to, limit, offset = a.Query.From, a.Query.To, a.Query.Limit, a.Query.Offset
	}
	var subject any
	if safeSubject(a.Subject) {
		subject = a.Subject
	}
	count := a.Count
	if count < 1 {
		count = 1
	}
	_, err := p.audit.Exec(ctx, `INSERT INTO public.platform_admin_audit (subject_id,route,outcome,window_from,window_to,page_limit,page_offset,event_count) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, subject, a.Route, a.Outcome, from, to, limit, offset, count)
	return err
}

// AuditContactDisclosure appends one disclosure evidence row (migration 000071)
// through the INSERT-only audit connection. Only opaque ids and enums are written.
func (p *pgRepository) AuditContactDisclosure(ctx context.Context, d contactDisclosureAudit) error {
	if p.audit == nil {
		return errors.New("disclosure audit unavailable")
	}
	var caseID any
	if d.CaseID != "" {
		caseID = d.CaseID
	}
	_, err := p.audit.Exec(ctx, `INSERT INTO public.platform_admin_contact_disclosure_audit
(disclosure_id,operator_subject_id,session_jti,customer_id,contact_field,purpose,case_id,outcome) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		d.RequestID, d.Subject, d.SessionJTI, d.CustomerID, d.Field, d.Purpose, caseID, d.Outcome)
	return err
}
func (p *pgRepository) Dashboard(ctx context.Context, q query, scope string, now time.Time) (dashboard, error) {
	out := dashboard{GeneratedAt: now.UTC(), Scope: scope, Window: window{q.From, q.To}, Metrics: []metric{}, Merchants: merchantPage{Items: []merchant{}, Limit: q.Limit, Offset: q.Offset}}
	tx, err := p.read.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// There are no raw row reads. Every value originates in the reviewed views.
	values := map[string]float64{}
	rows, err := tx.Query(ctx, `SELECT metric_id,coalesce(sum(value),0)::double precision FROM public.platform_admin_events_v1 WHERE observed_at >= $1 AND observed_at < $2 GROUP BY metric_id`, q.From, q.To)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		var value float64
		if err := rows.Scan(&id, &value); err != nil {
			rows.Close()
			return out, err
		}
		values[id] = value
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT metric_id,value FROM public.platform_admin_snapshot_v1`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		var value float64
		if err := rows.Scan(&id, &value); err != nil {
			rows.Close()
			return out, err
		}
		values[id] = value
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	// A zero count is supported only for recorded-evidence counts with an
	// initialized producer history. Empty history is unknown, never fake zero.
	var terminal, credits, moderation bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.platform_admin_events_v1 WHERE observed_at < $1 AND metric_id IN ('terminal_ended','terminal_failed','control_lost','runtime_lost','supervisor_interventions')),
        EXISTS(SELECT 1 FROM public.platform_admin_business_credits_v1 WHERE observed_at < $1),
        EXISTS(SELECT 1 FROM public.platform_admin_events_v1 WHERE observed_at < $1 AND metric_id IN ('moderation_blocked','moderation_approved','moderation_rejected'))`, q.To).Scan(&terminal, &credits, &moderation); err != nil {
		return out, err
	}
	var returnedCredits float64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(minutes),0)::double precision
        FROM public.platform_admin_business_credits_v1
        WHERE observed_at >= $1 AND observed_at < $2 AND entry_kind='adjustment' AND direction='credit'`, q.From, q.To).Scan(&returnedCredits); err != nil {
		return out, err
	}
	values["live_credit_minutes_refunded"] = returnedCredits
	var active float64
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT merchant_id)::double precision FROM public.platform_admin_merchants_v1 WHERE observed_at >= $1 AND observed_at < $2`, q.From, q.To).Scan(&active); err != nil {
		return out, err
	}
	values["active_merchants"] = active
	for _, s := range catalog {
		measured := s.availability == "available" || (terminal && (strings.HasPrefix(s.id, "terminal_") || s.id == "control_lost" || s.id == "runtime_lost" || s.id == "supervisor_interventions")) ||
			(credits && (s.id == "live_credit_minutes_used" || s.id == "live_credit_adjustments" || s.id == "live_credit_minutes_refunded")) || (moderation && strings.HasPrefix(s.id, "moderation_"))
		if measured {
			m := availableMetric(s.id, s.category, s.unit, s.reason, values[s.id])
			if s.id == "live_credit_adjustments" {
				m.Breakdown = []breakdown{}
				for _, r := range []string{"late_evidence_correction", "media_evidence_mismatch", "missing_corroboration", "end_not_after_start", "unbilled_missing_evidence", "redacted_other"} {
					m.Breakdown = append(m.Breakdown, breakdown{r, values["adjustment_reason_"+r]})
				}
			}
			if s.id == "terminal_ended" {
				m.Breakdown = []breakdown{}
				for _, r := range []string{"normal_end", "merchant_emergency_end", "entitlement_exhausted"} {
					m.Breakdown = append(m.Breakdown, breakdown{r, values["terminal_reason_"+r]})
				}
			}
			if s.id == "terminal_failed" {
				m.Breakdown = []breakdown{}
				for _, r := range []string{"runtime_lost", "runtime_error", "platform_failed", "media_failed", "cleanup_failed", "safety_failed", "control_lost"} {
					m.Breakdown = append(m.Breakdown, breakdown{r, values["terminal_failure_"+r]})
				}
			}
			out.Metrics = append(out.Metrics, m)
		} else {
			reason := s.reason
			if strings.HasPrefix(s.id, "terminal_") || s.id == "control_lost" || s.id == "runtime_lost" || s.id == "supervisor_interventions" || s.id == "live_credit_minutes_used" || s.id == "live_credit_adjustments" || s.id == "live_credit_minutes_refunded" || strings.HasPrefix(s.id, "moderation_") {
				reason = "no_recorded_producer_evidence"
			}
			out.Metrics = append(out.Metrics, missingMetric(s.id, s.category, s.unit, s.availability, reason))
		}
	}
	rows, err = tx.Query(ctx, `SELECT merchant_id::text,sum(sessions)::double precision FROM public.platform_admin_merchants_v1 WHERE observed_at >= $1 AND observed_at < $2 GROUP BY merchant_id ORDER BY merchant_id LIMIT $3 OFFSET $4`, q.From, q.To, q.Limit+1, q.Offset)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		var sessions float64
		if err := rows.Scan(&id, &sessions); err != nil {
			rows.Close()
			return out, err
		}
		out.Merchants.Items = append(out.Merchants.Items, merchant{ID: id, Sessions: availableMetric("sessions", "merchants", "count", "sessions_created_in_window", sessions), Margin: missingMetric("margin", "money", "USD", "unknown", "paid_revenue_and_all_actual_cost_inputs_required")})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	if len(out.Merchants.Items) > q.Limit {
		out.Merchants.HasMore = true
		out.Merchants.Items = out.Merchants.Items[:q.Limit]
	}
	business, leaders, err := readBusiness(ctx, tx, q, now)
	if err != nil {
		return out, err
	}
	out.Metrics = mergeMetrics(out.Metrics, business)
	out.TopMerchants = leaders
	return out, tx.Commit(ctx)
}

// Sessions live on the restricted audit connection (see migration 000070).
// Expired rows are removed in bounded batches on registration, so the table
// stays proportional to sessions issued in the last few minutes.
const sessionCleanupBatch = 100

func (p *pgRepository) RegisterSession(ctx context.Context, s adminSession, now time.Time) error {
	if p.audit == nil {
		return errors.New("session store unavailable")
	}
	_, err := p.audit.Exec(ctx, `WITH expired AS (
    DELETE FROM public.platform_admin_sessions WHERE jti IN (
        SELECT jti FROM public.platform_admin_sessions WHERE expires_at < $5 ORDER BY expires_at LIMIT $6 FOR UPDATE SKIP LOCKED))
INSERT INTO public.platform_admin_sessions (jti, subject_id, issued_at, expires_at) VALUES ($1, $2, $3, $4)`,
		s.JTI, s.Subject, s.IssuedAt, s.ExpiresAt, now.Add(-5*time.Minute), sessionCleanupBatch)
	return err
}
func (p *pgRepository) ActiveSession(ctx context.Context, jti, subject string, now time.Time) (adminSession, bool, error) {
	if p.audit == nil {
		return adminSession{}, false, errors.New("session store unavailable")
	}
	s := adminSession{JTI: jti, Subject: subject}
	err := p.audit.QueryRow(ctx, `SELECT issued_at, expires_at FROM public.platform_admin_sessions
WHERE jti=$1 AND subject_id=$2 AND revoked_at IS NULL AND expires_at > $3`, jti, subject, now).Scan(&s.IssuedAt, &s.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminSession{}, false, nil
	}
	if err != nil {
		return adminSession{}, false, err
	}
	s.IssuedAt, s.ExpiresAt = s.IssuedAt.UTC(), s.ExpiresAt.UTC()
	return s, true, nil
}

// RevokeSession is idempotent and race-safe: concurrent or repeated revocations
// all leave the same row state, and the first revocation time is kept.
func (p *pgRepository) RevokeSession(ctx context.Context, jti, subject string, now time.Time) error {
	if p.audit == nil {
		return errors.New("session store unavailable")
	}
	_, err := p.audit.Exec(ctx, `UPDATE public.platform_admin_sessions SET revoked_at=$3 WHERE jti=$1 AND subject_id=$2 AND revoked_at IS NULL`, jti, subject, now)
	return err
}
