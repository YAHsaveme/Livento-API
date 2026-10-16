package main

import (
	"math"
	"testing"
)

// Consumer evidence: Livento-Web origin/main df7b6bc, Platform Admin views.
var legacyVisibleMetricIDs = []string{
	"live_sessions_now", "terminal_failed", "control_lost", "runtime_lost",
	"supervisor_interventions", "orphan_egress_count",
	"moderation_approved", "moderation_blocked", "moderation_rejected",
	"llm_error_rate", "tts_error_rate", "lemonslice_error_rate", "fallbacks",
	"live_credit_minutes_used", "credit_granted_minutes", "live_credit_minutes_refunded",
	"provider_cost_per_live_minute", "estimated_cost_per_live_minute", "estimated_margin",
}

// Applied to real Dashboard/HTTP results, including empty, pre-history, populated,
// adjustment-only and initialized-but-empty windows. Never builds a mock catalog.
func assertDashboardMetricContract(t *testing.T, out dashboard, configured bool) {
	t.Helper()
	if !configured {
		// Use the same projection as the HTTP handler, with no configured estimates.
		out.Metrics = append(out.Metrics, configuredBusiness(adminConfig{}, out.Metrics)...)
	}
	seen := map[string]int{}
	for _, m := range out.Metrics {
		seen[m.ID]++
		if m.ID == "" || seen[m.ID] != 1 || m.Unit == "" || m.Category == "" || m.Reason == nil || *m.Reason == "" {
			t.Fatalf("duplicate or incomplete metric: %+v", m)
		}
		switch m.Availability {
		case "available":
			if m.Value == nil || math.IsNaN(*m.Value) || math.IsInf(*m.Value, 0) {
				t.Fatalf("available metric lacks finite evidence: %+v", m)
			}
		case "unknown", "unsupported":
			if m.Value != nil {
				t.Fatalf("unmeasured metric carries a number: %+v", m)
			}
		default:
			t.Fatalf("invalid availability: %+v", m)
		}
	}
	for _, id := range legacyVisibleMetricIDs {
		if seen[id] != 1 {
			t.Fatalf("visible metric %s emitted %d times", id, seen[id])
		}
	}
	for _, s := range catalog {
		if seen[s.id] != 1 {
			t.Fatalf("catalog metric %s omitted", s.id)
		}
	}
	for _, id := range []string{"provider_cost_per_live_minute", "margin"} {
		m := valueOf(t, out, id)
		if m.Availability != "unknown" || m.Value != nil {
			t.Fatalf("configured estimates became actual spend/margin: %+v", m)
		}
	}
	for id, reason := range map[string]string{
		"live_sessions_now":            "business_status_snapshot_not_provider_health",
		"orphan_egress_count":          "non_stopped_ledger_records_for_terminal_sessions_not_provider_proof",
		"terminal_failed":              "recorded_execution_outcomes_not_distinct_business_sessions",
		"control_lost":                 "recorded_execution_outcomes_not_distinct_business_sessions",
		"runtime_lost":                 "recorded_execution_outcomes_not_distinct_business_sessions",
		"supervisor_interventions":     "recorded_supervisor_terminal_decisions",
		"moderation_approved":          "recorded_moderation_decisions_only",
		"moderation_blocked":           "recorded_moderation_decisions_only",
		"moderation_rejected":          "recorded_moderation_decisions_only",
		"live_credit_minutes_used":     "net_ledger_debits_minus_adjustment_credits_booked_in_window",
		"live_credit_minutes_refunded": "recorded_adjustment_credits_not_cash_refunds",
		"credit_granted_minutes":       "recorded_grants_not_paid_sales",
	} {
		m := valueOf(t, out, id)
		if m.Availability == "unknown" {
			reason = "no_recorded_producer_evidence"
			if id == "credit_granted_minutes" {
				reason = "no_recorded_credit_evidence"
			}
		} else if m.Availability != "available" {
			t.Fatalf("recorded metric has invalid classification: %+v", m)
		}
		if *m.Reason != reason {
			t.Fatalf("%s reason=%q want=%q", id, *m.Reason, reason)
		}
		if (id == "live_sessions_now" || id == "orphan_egress_count") && m.Availability != "available" {
			t.Fatalf("snapshot count must be available: %+v", m)
		}
	}
	for _, id := range []string{"llm_error_rate", "tts_error_rate", "lemonslice_error_rate", "fallbacks"} {
		m := valueOf(t, out, id)
		if m.Availability != "unsupported" || m.Value != nil {
			t.Fatalf("unproven provider producer became numeric: %+v", m)
		}
		want := "no_complete_provider_attempt_denominator"
		if id == "fallbacks" {
			want = "no_durable_fallback_producer"
		}
		if *m.Reason != want {
			t.Fatalf("unsupported metric lost producer gap: %+v", m)
		}
	}
	if configured {
		for _, input := range out.CostInputs {
			if input.Provenance != "configured_estimate" || input.Reason == "" || (input.Availability == "available") != (input.Value != nil) {
				t.Fatalf("configured input provenance or availability lost: %+v", input)
			}
		}
		for _, id := range []string{"estimated_cost_per_live_minute", "estimated_margin"} {
			m := valueOf(t, out, id)
			if m.Availability == "available" && *m.Reason != "configured_estimate_not_actual_spend_or_paid_margin" {
				t.Fatalf("estimate provenance lost: %+v", m)
			}
		}
	} else {
		for id, reason := range map[string]string{
			"estimated_cost_per_live_minute": "all_four_cost_inputs_required",
			"estimated_margin":               "configured_price_and_all_costs_and_recorded_credit_units_required",
		} {
			m := valueOf(t, out, id)
			if m.Availability != "unknown" || m.Value != nil || *m.Reason != reason {
				t.Fatalf("unconfigured estimate became measured: %+v", m)
			}
		}
	}
}
