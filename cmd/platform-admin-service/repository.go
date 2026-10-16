package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepository struct{ read, audit, settings, commands *pgxpool.Pool }

var safeViews = []string{"platform_admin_events_v1", "platform_admin_snapshot_v1", "platform_admin_merchants_v1", "platform_admin_business_cohorts_v1", "platform_admin_business_lives_v1", "platform_admin_business_credits_v1"}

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
        OR ($1='audit' AND (has_table_privilege(current_user,c.oid,'SELECT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
            OR has_any_column_privilege(current_user,c.oid,'SELECT,UPDATE')
            OR (c.relname<>'platform_admin_audit' AND (has_table_privilege(current_user,c.oid,'INSERT') OR has_any_column_privilege(current_user,c.oid,'INSERT')))))
    )
)
AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='public' AND f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE'))
FROM role r`, kind, safeViews).Scan(&safe)
	if err != nil || !safe {
		return errors.New("platform administrator database role has unsafe privileges")
	}
	if kind == "read" {
		for _, v := range safeViews {
			var granted bool
			if err := p.QueryRow(ctx, `SELECT has_table_privilege(current_user,$1,'SELECT')`, "public."+v).Scan(&granted); err != nil || !granted {
				return errors.New("aggregate view SELECT grant required")
			}
		}
	} else {
		var granted bool
		if err := p.QueryRow(ctx, `SELECT has_table_privilege(current_user,'public.platform_admin_audit','INSERT')`).Scan(&granted); err != nil || !granted {
			return errors.New("append-only audit INSERT grant required")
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
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.platform_admin_events_v1 WHERE metric_id='terminal_ended'),
        EXISTS(SELECT 1 FROM public.platform_admin_events_v1 WHERE metric_id IN ('live_credit_minutes_used','live_credit_adjustments')),
        EXISTS(SELECT 1 FROM public.platform_admin_events_v1 WHERE metric_id IN ('moderation_blocked','moderation_approved','moderation_rejected'))`).Scan(&terminal, &credits, &moderation); err != nil {
		return out, err
	}
	var active float64
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT merchant_id)::double precision FROM public.platform_admin_merchants_v1 WHERE observed_at >= $1 AND observed_at < $2`, q.From, q.To).Scan(&active); err != nil {
		return out, err
	}
	values["active_merchants"] = active
	for _, s := range catalog {
		measured := s.availability == "available" || (terminal && (strings.HasPrefix(s.id, "terminal_") || s.id == "control_lost" || s.id == "runtime_lost" || s.id == "supervisor_interventions")) ||
			(credits && (s.id == "live_credit_minutes_used" || s.id == "live_credit_adjustments")) || (moderation && strings.HasPrefix(s.id, "moderation_"))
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
			if strings.HasPrefix(s.id, "terminal_") || s.id == "control_lost" || s.id == "runtime_lost" || s.id == "supervisor_interventions" || s.id == "live_credit_minutes_used" || s.id == "live_credit_adjustments" || strings.HasPrefix(s.id, "moderation_") {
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
	out.Metrics = append(out.Metrics, business...)
	out.TopMerchants = leaders
	return out, tx.Commit(ctx)
}
