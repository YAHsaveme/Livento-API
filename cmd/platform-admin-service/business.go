package main

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

func businessValue(id, unit, reason string, value float64) metric {
	return availableMetric(id, "business", unit, reason, value)
}
func businessMissing(id, unit, reason string) metric {
	return missingMetric(id, "business", unit, "unknown", reason)
}

// All reads use restricted views in the same read-only, repeatable-read snapshot.
// No customer/provider payload, raw identity or write path is introduced.
func readBusiness(ctx context.Context, tx pgx.Tx, q query, now time.Time) ([]metric, []creditMerchant, error) {
	out := []metric{}
	leaders := []creditMerchant{}
	cutoff := q.To
	if now.Before(cutoff) {
		cutoff = now
	}
	var created, connected, sessions, live, immature, repeated, unmeasured float64
	var firstLiveMedian *float64
	err := tx.QueryRow(ctx, `WITH cohort AS (
        SELECT *, facebook_at >= cohort_at AND facebook_at < $3 AS connected,
            session_at >= facebook_at AND session_at < $3 AS session,
            first_live_at >= session_at AND first_live_at < $3 AS live
        FROM public.platform_admin_business_cohorts_v1 WHERE cohort_at >= $1 AND cohort_at < $2 AND cohort_at < $3
    ) SELECT count(*)::double precision,
        count(*) FILTER (WHERE connected)::double precision,
        count(*) FILTER (WHERE connected AND session)::double precision,
        count(*) FILTER (WHERE connected AND session AND live)::double precision,
        count(*) FILTER (WHERE connected AND session AND live AND first_live_at + interval '7 days' > $3)::double precision,
        count(*) FILTER (WHERE connected AND session AND live AND first_live_at + interval '7 days' <= $3
			AND second_live_at <= first_live_at + interval '7 days' AND second_live_at < $3)::double precision,
		count(*) FILTER (WHERE connected AND session AND unmeasured_live_at < $3)::double precision,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY (extract(epoch FROM first_live_at - cohort_at) * 1000)::double precision)
			FILTER (WHERE connected AND session AND live)
		FROM cohort`, q.From, q.To, cutoff).Scan(&created, &connected, &sessions, &live, &immature, &repeated, &unmeasured, &firstLiveMedian)
	if err != nil {
		return nil, nil, err
	}
	for _, item := range []struct {
		id    string
		value float64
	}{
		{"activation_workspaces", created}, {"activation_facebook", connected},
		{"activation_sessions", sessions}, {"activation_first_live", live},
	} {
		m := businessValue(item.id, "count", "workspace_creation_cohort_recorded_stages_in_sequence", item.value)
		if item.id == "activation_first_live" && unmeasured > 0 {
			m = businessMissing(item.id, "count", "cohort_first_broadcast_timestamp_coverage_incomplete")
		}
		out = append(out, m)
	}
	repeat := businessMissing("activation_repeat_live_7d", "count", "no_first_live_cohort")
	if unmeasured > 0 {
		repeat.Reason = strptr("cohort_first_broadcast_timestamp_coverage_incomplete")
	} else if live > 0 {
		if immature > 0 {
			repeat.Reason = strptr("cohort_seven_day_followup_incomplete")
		} else {
			repeat = businessValue(repeat.ID, repeat.Unit, "distinct_business_sessions_within_seven_days_of_first_live", repeated)
		}
	}
	out = append(out, repeat, firstLiveLatency(created, live, unmeasured, firstLiveMedian))
	core, err := readLiveCore(ctx, tx, q.From, cutoff)
	if err != nil {
		return nil, nil, err
	}
	out = append(out, core...)

	var total, success, failed, canceled, incidents, aired, exhausted, missingDuration float64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(samples),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE outcome='ENDED' AND reason IN ('normal_end','merchant_emergency_end','entitlement_exhausted')),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE outcome='FAILED'),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE outcome='CANCELED'),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE outcome='FAILED' OR supervisor),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE reached_live),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE reached_live AND reason='entitlement_exhausted'),0)::double precision,
        coalesce(sum(samples) FILTER (WHERE reached_live AND duration_ms IS NULL),0)::double precision
        FROM public.platform_admin_business_lives_v1 WHERE observed_at >= $1 AND observed_at < $2`, q.From, cutoff).
		Scan(&total, &success, &failed, &canceled, &incidents, &aired, &exhausted, &missingDuration)
	if err != nil {
		return nil, nil, err
	}
	successRate := businessMissing("live_success_rate", "percent", "no_recorded_terminal_denominator")
	incidentRate := businessMissing("incident_rate_per_100_lives", "percent", "no_recorded_terminal_denominator")
	count := businessMissing("successful_lives", "count", "no_recorded_terminal_evidence")
	if total > 0 {
		successRate = businessValue(successRate.ID, successRate.Unit, "successful_ended_over_recorded_terminal_executions", 100*success/total)
		successRate.Breakdown = []breakdown{{"successful_ended", success}, {"failed", failed}, {"canceled", canceled}}
		incidentRate = businessValue(incidentRate.ID, incidentRate.Unit, "failed_or_supervisor_terminal_executions_counted_once", 100*incidents/total)
		count = businessValue(count.ID, count.Unit, "recorded_successful_terminal_executions", success)
	}
	out = append(out, successRate, incidentRate, count)
	exhaustion := businessMissing("credit_exhaustion_share", "percent", "no_recorded_on_air_terminal_denominator")
	if aired > 0 {
		exhaustion = businessValue(exhaustion.ID, exhaustion.Unit, "credit_exhausted_over_terminal_executions_that_reached_live", 100*exhausted/aired)
	}
	out = append(out, exhaustion)
	durationReason := "no_recorded_on_air_terminal_denominator"
	var median, p90 *float64
	if aired > 0 && missingDuration == 0 {
		err = tx.QueryRow(ctx, `SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms),
            percentile_cont(0.9) WITHIN GROUP (ORDER BY duration_ms)
            FROM public.platform_admin_business_lives_v1 l CROSS JOIN LATERAL generate_series(1,l.samples) sample
            WHERE observed_at >= $1 AND observed_at < $2 AND reached_live`, q.From, cutoff).Scan(&median, &p90)
		if err != nil {
			return nil, nil, err
		}
		durationReason = "exact_generation_first_broadcast_to_terminal_not_confirmed_external_stop"
	} else if missingDuration > 0 {
		durationReason = "on_air_terminal_timestamp_coverage_incomplete"
	}
	for _, item := range []struct {
		id    string
		value *float64
	}{{"live_duration_median_ms", median}, {"live_duration_p90_ms", p90}} {
		m := businessMissing(item.id, "ms", durationReason)
		if item.value != nil {
			m = businessValue(item.id, "ms", durationReason, *item.value)
		}
		out = append(out, m)
	}

	var creditHistory bool
	var grants, gross, adjusted float64
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.platform_admin_business_credits_v1 WHERE observed_at < $2),
        coalesce(sum(minutes) FILTER (WHERE entry_kind='grant'),0),
        coalesce(sum(minutes) FILTER (WHERE entry_kind='usage'),0),
        coalesce(sum(CASE WHEN direction='credit' THEN minutes ELSE -minutes END) FILTER (WHERE entry_kind='adjustment'),0)
        FROM public.platform_admin_business_credits_v1 WHERE observed_at >= $1 AND observed_at < $2`, q.From, cutoff).
		Scan(&creditHistory, &grants, &gross, &adjusted)
	if err != nil {
		return nil, nil, err
	}
	for _, item := range []struct {
		id, reason string
		value      float64
	}{
		{"credit_granted_minutes", "recorded_grants_not_paid_sales", grants},
		{"credit_usage_minutes_gross", "usage_debits_booked_in_window_before_adjustments", gross},
		{"credit_adjusted_minutes", "signed_adjustment_credits_minus_debits_not_cash_refunds", adjusted},
	} {
		m := businessMissing(item.id, "minutes", "no_recorded_credit_evidence")
		if creditHistory {
			m = businessValue(item.id, "minutes", item.reason, item.value)
		}
		out = append(out, m)
	}
	utilization := businessMissing("credit_utilization", "percent", "no_grant_denominator_in_window")
	if grants > 0 {
		utilization = businessValue(utilization.ID, utilization.Unit, "window_usage_debits_over_grants_can_exceed_100", 100*gross/grants)
	}
	out = append(out, utilization)
	low := businessMissing("low_balance_merchant_share", "percent", "low_balance_threshold_not_configured")
	if q.LowBalanceThreshold != nil {
		funded, below, err := readLowBalanceWalletCounts(ctx, tx, now, *q.LowBalanceThreshold)
		if err != nil {
			return nil, nil, err
		}
		if funded == 0 {
			low.Reason = strptr("no_recorded_granted_merchant_denominator")
		} else {
			low = businessValue(low.ID, low.Unit, "current_unexpired_funded_wallets_below_configured_threshold", 100*below/funded)
		}
	}
	out = append(out, low)
	rows, err := tx.Query(ctx, `SELECT merchant_id::text,sum(minutes) FROM public.platform_admin_business_credits_v1
        WHERE observed_at >= $1 AND observed_at < $2 AND entry_kind='usage' GROUP BY merchant_id
        HAVING sum(minutes)>0 ORDER BY sum(minutes) DESC,merchant_id LIMIT 5`, q.From, cutoff)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var top float64
	for rows.Next() {
		var leader creditMerchant
		if err := rows.Scan(&leader.ID, &leader.Minutes); err != nil {
			return nil, nil, err
		}
		top += leader.Minutes
		leaders = append(leaders, leader)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	concentration := businessMissing("top_five_minutes_share", "percent", "no_usage_minute_denominator_in_window")
	if gross > 0 {
		concentration = businessValue(concentration.ID, concentration.Unit, "top_five_merchants_share_of_booked_usage_debits", 100*top/gross)
	}
	out = append(out, concentration)
	for _, id := range []string{"orders", "gmv", "comment_to_order_conversion", "viewers_per_live", "comment_answered_rate"} {
		unit := "percent"
		if id == "orders" || id == "viewers_per_live" {
			unit = "count"
		}
		if id == "gmv" {
			unit = "USD"
		}
		out = append(out, missingMetric(id, "business", unit, "unsupported", "no_commerce_audience_or_per_comment_attribution_producer"))
	}
	return out, leaders, nil
}

func strptr(s string) *string { return &s }

// Wallet health is a current snapshot, independent of the selected usage window.
// Uncaptured pre-cutover accounts still use their unlimited ledger net balance.
func readLowBalanceWalletCounts(ctx context.Context, tx pgx.Tx, now time.Time, threshold float64) (funded, below float64, err error) {
	err = tx.QueryRow(ctx, `WITH wallets AS (
 SELECT merchant_id,sum(CASE WHEN direction='credit' THEN minutes ELSE -minutes END) AS balance,
 bool_or(entry_kind='grant') AS funded
 FROM public.platform_admin_business_credits_v1 WHERE observed_at < $1 GROUP BY merchant_id
 ), lots AS (
 SELECT merchant_id,coalesce(sum(remaining_ms) FILTER
 (WHERE available_at <= $1 AND (expires_at IS NULL OR expires_at > $1)),0)::double precision/60000 AS balance
 FROM public.platform_admin_business_credit_lots_v1 GROUP BY merchant_id
 ) SELECT count(*) FILTER (WHERE funded)::double precision,
 count(*) FILTER (WHERE funded AND greatest(coalesce(lots.balance,wallets.balance),0) < $2)::double precision
 FROM wallets LEFT JOIN lots USING (merchant_id)`, now, threshold).Scan(&funded, &below)
	return
}

// Latency runs from workspace creation (cohort_at), not account signup, to the
// first evidenced broadcast. Workspaces not yet live are excluded from the
// median and reported only in the breakdown; any coverage gap stays unknown.
func firstLiveLatency(created, live, unmeasured float64, median *float64) metric {
	m := missingMetric("time_to_first_live_ms", "live_quality", "ms", "unknown", "no_first_live_in_cohort")
	if unmeasured > 0 {
		m.Reason = strptr("cohort_first_broadcast_timestamp_coverage_incomplete")
		return m
	}
	if live <= 0 || median == nil || math.IsNaN(*median) || math.IsInf(*median, 0) || *median < 0 {
		return m
	}
	m = availableMetric(m.ID, m.Category, m.Unit, "median_workspace_creation_to_first_evidenced_broadcast_not_yet_live_excluded", *median)
	m.Breakdown = []breakdown{{"first_live", live}, {"not_yet_live", created - live}}
	return m
}

// MVP M2 live core, read only from the restricted per-execution projection
// (migration 000073). Each execution carries its session's FINAL outcome, so a
// failed earlier generation of a later-ended session, or any execution of a
// still-open session, is OPEN. A session is counted once. On-air time is exact
// generation evidence to terminal, never booked credit minutes. Any execution
// that claims a broadcast without exact-generation evidence makes success,
// on-air time and week-four retention unprovable (unknown, never zero).
func readLiveCore(ctx context.Context, tx pgx.Tx, from, cutoff time.Time) ([]metric, error) {
	classes := map[string]float64{}
	rows, err := tx.Query(ctx, `SELECT CASE WHEN NOT bool_or(session_final) THEN 'not_final'
            WHEN bool_or(outcome='ENDED' AND on_air_started_at IS NOT NULL) THEN 'successful'
            WHEN bool_or(outcome='FAILED') THEN 'failed'
            WHEN bool_or(outcome='CANCELED') THEN 'canceled'
            WHEN bool_or(outcome='ENDED' AND NOT reached_live) THEN 'ended_without_broadcast'
            ELSE 'unreconciled' END
        FROM public.platform_admin_business_executions_v1 WHERE observed_at >= $1 AND observed_at < $2
        GROUP BY merchant_id, business_session_id`, from, cutoff)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var class string
		if err := rows.Scan(&class); err != nil {
			rows.Close()
			return nil, err
		}
		classes[class]++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var unevidenced, onAirMs, liveShops float64
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE reached_live AND on_air_started_at IS NULL)::double precision,
        coalesce(sum(on_air_ms) FILTER (WHERE on_air_started_at IS NOT NULL),0)::double precision,
        count(DISTINCT merchant_id) FILTER (WHERE on_air_started_at IS NOT NULL)::double precision
        FROM public.platform_admin_business_executions_v1 WHERE observed_at >= $1 AND observed_at < $2`, from, cutoff).
		Scan(&unevidenced, &onAirMs, &liveShops); err != nil {
		return nil, err
	}
	// Week four is [first + 21d, first + 28d) after the shop's first qualifying
	// live; only cohorts whose whole week four precedes the cutoff are mature.
	var cohort, mature, retained, unmeasured float64
	if err := tx.QueryRow(ctx, `WITH cohort AS (
            SELECT c.first_live_at + interval '28 days' <= $2 AS mature, c.unmeasured_live_at < $2 AS unmeasured,
                EXISTS(SELECT 1 FROM public.platform_admin_business_executions_v1 e WHERE e.merchant_id=c.merchant_id
                    AND e.on_air_started_at >= c.first_live_at + interval '21 days'
                    AND e.on_air_started_at < c.first_live_at + interval '28 days') AS retained
            FROM public.platform_admin_business_cohorts_v1 c WHERE c.first_live_at >= $1 AND c.first_live_at < $2
        ) SELECT count(*)::double precision, count(*) FILTER (WHERE mature)::double precision,
            count(*) FILTER (WHERE mature AND retained)::double precision, count(*) FILTER (WHERE unmeasured)::double precision
        FROM cohort`, from, cutoff).Scan(&cohort, &mature, &retained, &unmeasured); err != nil {
		return nil, err
	}
	sessions := 0.0
	for _, n := range classes {
		sessions += n
	}
	gap := "execution_broadcast_evidence_coverage_incomplete"
	successful := missingMetric("successful_sessions_count", "operations", "count", "unknown", "no_business_session_execution_in_window")
	failed := missingMetric("failed_sessions_count", "operations", "count", "unknown", "no_business_session_execution_in_window")
	if sessions > 0 {
		failed = availableMetric(failed.ID, failed.Category, failed.Unit, "distinct_final_business_sessions_last_execution_failed", classes["failed"])
		if unevidenced > 0 {
			successful.Reason = strptr(gap)
		} else {
			successful = availableMetric(successful.ID, successful.Category, successful.Unit, "distinct_final_business_sessions_last_execution_ended_after_evidenced_broadcast", classes["successful"])
			successful.Breakdown = []breakdown{}
			for _, class := range []string{"successful", "failed", "canceled", "ended_without_broadcast", "not_final", "unreconciled"} {
				if classes[class] > 0 {
					successful.Breakdown = append(successful.Breakdown, breakdown{class, classes[class]})
				}
			}
		}
	}
	hours := missingMetric("ai_live_hours_per_shop_week", "live_quality", "hours/shop/week", "unknown", "no_evidenced_on_air_execution_in_window")
	weeks := cutoff.Sub(from).Hours() / (24 * 7)
	if unevidenced > 0 {
		hours.Reason = strptr(gap)
	} else if liveShops > 0 && weeks > 0 {
		onAir := onAirMs / 3600000
		hours = availableMetric(hours.ID, hours.Category, hours.Unit, "exact_generation_on_air_hours_over_live_shops_over_window_weeks_not_booked_credit", onAir/liveShops/weeks)
		hours.Breakdown = []breakdown{{"on_air_hours", onAir}, {"live_shops", liveShops}}
	}
	shops := missingMetric("shops_live_week4", "merchants", "count", "unknown", "no_mature_first_live_cohort")
	retention := missingMetric("live_retention_week4", "merchants", "percent", "unsupported", "no_complete_week_four_live_cohort_followup_not_product_user_retention")
	if unevidenced > 0 || unmeasured > 0 {
		shops.Reason = strptr(gap)
	} else if mature > 0 {
		shops = availableMetric(shops.ID, shops.Category, shops.Unit, "mature_first_live_cohort_shops_with_evidenced_broadcast_21d_to_28d", retained)
	}
	return []metric{successful, failed, hours, shops, retention}, nil
}

// A measured metric replaces the catalog placeholder with the same ID in place;
// IDs absent from the base are appended once, so each ID is emitted once.
func mergeMetrics(base, measured []metric) []metric {
	index := make(map[string]int, len(base))
	for i, m := range base {
		index[m.ID] = i
	}
	for _, m := range measured {
		if i, ok := index[m.ID]; ok {
			base[i] = m
			continue
		}
		index[m.ID] = len(base)
		base = append(base, m)
	}
	return base
}

// Estimates use configured rates and observed ledger units, never actual spend
// or paid revenue. Missing inputs and non-finite derived values stay unknown.
func configuredBusiness(c adminConfig, metrics []metric) []metric {
	values := map[string]*float64{}
	for _, m := range metrics {
		if m.Availability == "available" {
			values[m.ID] = m.Value
		}
	}
	out := []metric{}
	price, priceSet, _ := parseCost(c.CreditPrice)
	threshold, thresholdSet, _ := parseCost(c.LowBalanceThreshold)
	for _, item := range []struct {
		id, unit string
		value    *float64
		set      bool
	}{
		{"credit_minute_price", "USD/minute", price, priceSet},
		{"low_balance_threshold", "minutes", threshold, thresholdSet},
	} {
		m := businessMissing(item.id, item.unit, "operator_input_not_configured")
		if item.set {
			m = businessValue(item.id, item.unit, "operator_configured_not_observed_revenue", *item.value)
		}
		out = append(out, m)
	}
	rate := 0.0
	configured := true
	for _, p := range costProviders {
		value, set, err := parseCost(c.CostInputs[p])
		if !set || err != nil {
			configured = false
			break
		}
		rate += *value
	}
	finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
	configured = configured && finite(rate)
	estimate := func(id, unit string, value *float64, ready bool, reason string) {
		m := businessMissing(id, unit, reason)
		if ready && value != nil && finite(*value) {
			m = businessValue(id, unit, "configured_estimate_not_actual_spend_or_paid_margin", *value)
		}
		out = append(out, m)
	}
	estimate("estimated_cost_per_live_minute", "USD/minute", &rate, configured, "all_four_cost_inputs_required")
	costPerSuccess, margin := 0.0, 0.0
	gross, success, net := values["credit_usage_minutes_gross"], values["successful_lives"], values["live_credit_minutes_used"]
	costReady := configured && gross != nil && success != nil && *success > 0
	if costReady {
		costPerSuccess = rate * *gross / *success
	}
	estimate("estimated_cost_per_successful_live", "USD", &costPerSuccess, costReady, "configured_costs_and_recorded_usage_and_success_denominator_required")
	marginReady := configured && priceSet && gross != nil && net != nil
	if marginReady {
		margin = *price**net - rate**gross
	}
	estimate("estimated_margin", "USD", &margin, marginReady, "configured_price_and_all_costs_and_recorded_credit_units_required")
	return out
}
