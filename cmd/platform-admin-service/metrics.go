package main

import (
	"errors"
	"math"
	"strconv"
	"time"
)

type breakdown struct {
	Reason string  `json:"reason"`
	Value  float64 `json:"value"`
}
type metric struct {
	ID           string      `json:"id"`
	Category     string      `json:"category"`
	Availability string      `json:"availability"`
	Value        *float64    `json:"value"`
	Unit         string      `json:"unit"`
	Reason       *string     `json:"reason"`
	Breakdown    []breakdown `json:"breakdown,omitempty"`
}
type merchant struct {
	ID       string `json:"merchant_id"`
	Sessions metric `json:"sessions"`
	Margin   metric `json:"margin"`
}
type merchantPage struct {
	Items   []merchant `json:"items"`
	Limit   int        `json:"limit"`
	Offset  int        `json:"offset"`
	HasMore bool       `json:"has_more"`
}
type dashboard struct {
	GeneratedAt  time.Time        `json:"generated_at"`
	Scope        string           `json:"measurement_scope"`
	Window       window           `json:"window"`
	Metrics      []metric         `json:"metrics"`
	Merchants    merchantPage     `json:"merchants"`
	CostInputs   []costInput      `json:"cost_inputs"`
	TopMerchants []creditMerchant `json:"business_top_merchants"`
}

type creditMerchant struct {
	ID      string  `json:"merchant_id"`
	Minutes float64 `json:"minutes"`
}

// costInput is an operator-configured estimate, never observed spend or margin.
type costInput struct {
	Provider     string   `json:"provider"`
	Availability string   `json:"availability"`
	Value        *float64 `json:"value"`
	Unit         string   `json:"unit"`
	Provenance   string   `json:"provenance"`
	Reason       string   `json:"reason"`
}

var costProviders = []string{"lemonslice_over_cap", "llm", "gpu", "livekit"}

func costEnv(p string) string {
	return "LIVENTO_PLATFORM_ADMIN_COST_" + map[string]string{"lemonslice_over_cap": "LEMONSLICE_OVER_CAP", "llm": "LLM", "gpu": "GPU", "livekit": "LIVEKIT"}[p] + "_USD_PER_MINUTE"
}

// parseCost: empty = unset (unknown); otherwise a finite nonnegative number (0 is a supplied value).
func parseCost(raw string) (*float64, bool, error) {
	if raw == "" {
		return nil, false, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil, false, errors.New("invalid cost input")
	}
	return &v, true, nil
}

func (c adminConfig) costInputs() []costInput {
	out := make([]costInput, 0, len(costProviders))
	for _, p := range costProviders {
		ci := costInput{Provider: p, Availability: "unknown", Unit: "USD/minute", Provenance: "configured_estimate", Reason: "cost_input_not_configured"}
		if v, ok, err := parseCost(c.CostInputs[p]); ok && err == nil {
			ci.Availability, ci.Value, ci.Reason = "available", v, "operator_configured_estimate_not_observed_spend"
		}
		out = append(out, ci)
	}
	return out
}

type metricSpec struct{ id, category, unit, availability, reason string }

var catalog = []metricSpec{
	{"live_sessions_now", "operations", "count", "available", "business_status_snapshot_not_provider_health"},
	{"terminal_ended", "operations", "count", "unknown", "recorded_execution_outcomes_not_distinct_business_sessions"},
	{"terminal_failed", "operations", "count", "unknown", "recorded_execution_outcomes_not_distinct_business_sessions"},
	{"control_lost", "operations", "count", "unknown", "recorded_execution_outcomes_not_distinct_business_sessions"},
	{"runtime_lost", "operations", "count", "unknown", "recorded_execution_outcomes_not_distinct_business_sessions"},
	{"supervisor_interventions", "operations", "count", "unknown", "recorded_supervisor_terminal_decisions"},
	{"business_terminal_divergence", "operations", "count", "available", "current_generation_only"},
	{"orphan_egress_count", "operations", "count", "available", "non_stopped_ledger_records_for_terminal_sessions_not_provider_proof"},
	{"stuck_session_count", "operations", "count", "unsupported", "no_agreed_stuck_deadline_or_producer"},
	{"fault_to_safe_stop_ms", "operations", "ms", "unsupported", "no_correlated_fault_and_confirmed_safe_stop_producer"},
	{"ingest_health", "live_quality", "percent", "unknown", "no_complete_ingest_health_coverage"},
	{"egress_health", "live_quality", "percent", "unknown", "no_complete_egress_health_coverage"},
	{"prepare_to_on_air_ms", "live_quality", "ms", "unsupported", "preparation_events_lack_execution_generation_correlation"},
	{"facebook_externally_ended", "live_quality", "count", "unsupported", "platform_failure_does_not_prove_external_end"},
	{"comment_to_speech_ms", "ai_quality", "ms", "unsupported", "no_correlated_delivered_speech_latency_producer"},
	{"moderation_blocked", "ai_quality", "count", "unknown", "recorded_moderation_decisions_only"},
	{"moderation_approved", "ai_quality", "count", "unknown", "recorded_moderation_decisions_only"},
	{"moderation_rejected", "ai_quality", "count", "unknown", "recorded_moderation_decisions_only"},
	{"fallbacks", "ai_quality", "count", "unsupported", "no_durable_fallback_producer"},
	{"llm_error_rate", "ai_quality", "percent", "unsupported", "no_complete_provider_attempt_denominator"},
	{"tts_error_rate", "ai_quality", "percent", "unsupported", "no_complete_provider_attempt_denominator"},
	{"lemonslice_error_rate", "ai_quality", "percent", "unsupported", "no_complete_provider_attempt_denominator"},
	{"live_credit_minutes_sold", "money", "minutes", "unknown", "credit_grants_do_not_prove_paid_sales"},
	{"live_credit_minutes_used", "money", "minutes", "unknown", "net_ledger_debits_minus_adjustment_credits_booked_in_window"},
	{"live_credit_minutes_refunded", "money", "minutes", "unknown", "recorded_adjustment_credits_not_cash_refunds"},
	{"live_credit_adjustments", "money", "count", "unknown", "recorded_ledger_adjustments_including_zero_amount_audits"},
	{"provider_cost_per_live_minute", "money", "USD/minute", "unknown", "all_actual_cost_inputs_and_billable_units_required"},
	{"margin", "money", "USD", "unknown", "paid_revenue_and_all_actual_cost_inputs_required"},
	{"active_merchants", "merchants", "count", "available", "merchants_with_sessions_created_in_window"},
	{"onboarding_completion", "merchants", "percent", "unsupported", "no_canonical_onboarding_completion_producer"},
	{"viewers", "merchants", "count", "unknown", "no_complete_viewer_measurement"},
	{"comments", "merchants", "count", "unknown", "inbox_intake_is_not_complete_platform_comment_measurement"},
	{"successful_sessions_count", "operations", "count", "unsupported", "terminal_execution_aggregates_do_not_prove_distinct_successful_business_sessions"},
	{"failed_sessions_count", "operations", "count", "unsupported", "terminal_execution_aggregates_do_not_prove_distinct_failed_business_sessions"},
	{"ai_live_hours_per_shop_week", "live_quality", "hours/shop/week", "unsupported", "booked_credit_usage_is_not_complete_on_air_duration_per_shop_week"},
	{"time_to_first_live_ms", "live_quality", "ms", "unknown", "ordered_first_live_cohort_latency_coverage_not_verified"},
	{"comment_answer_correctness_rate", "ai_quality", "percent", "unsupported", "no_correlated_delivered_answer_review_rubric_or_complete_denominator"},
	{"shops_live_week4", "merchants", "count", "unsupported", "first_and_second_live_projection_cannot_observe_all_week_four_lives"},
	{"live_retention_week4", "merchants", "percent", "unsupported", "no_complete_week_four_live_cohort_followup_not_product_user_retention"},
	{"trial_to_paid_conversion", "money", "percent", "unsupported", "no_canonical_trial_enrollment_or_trial_to_payment_attribution"},
	{"website_to_signup_conversion", "merchants", "percent", "unsupported", "no_reviewed_consented_website_visitor_to_customer_identity_attribution"},
}

func availableMetric(id, category, unit, reason string, value float64) metric {
	return metric{ID: id, Category: category, Unit: unit, Availability: "available", Value: &value, Reason: &reason}
}
func missingMetric(id, category, unit, availability, reason string) metric {
	return metric{ID: id, Category: category, Unit: unit, Availability: availability, Reason: &reason}
}
