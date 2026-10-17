package main

import (
	"math"
	"time"
)

// The existing metric envelope remains the measurement contract. These fields
// describe evidence and card dependencies; a target is never a measured value.
type foundationMetric struct {
	metric
	MeasurementKind     string             `json:"measurement_kind"`
	Source              string             `json:"source"`
	SourceRoute         string             `json:"source_route"`
	CoverageScope       string             `json:"coverage_scope"`
	ProducerGap         string             `json:"producer_gap"`
	BlockedCards        []string           `json:"blocked_cards"`
	LatestSourceEventAt AnalyticsTimestamp `json:"latest_source_event_at"`
	SourceFreshness     AnalyticsMetric    `json:"source_freshness_seconds"`
	Target              *float64           `json:"target,omitempty"`
	TargetOperator      string             `json:"target_operator,omitempty"`
	Inputs              []costInput        `json:"inputs,omitempty"`
}

type foundationQualityReport struct {
	AnalyticsDataQualityReport
	ContractVersion string             `json:"contract_version"`
	ObservedAt      time.Time          `json:"observed_at"`
	Window          window             `json:"window"`
	TimeZone        string             `json:"time_zone"`
	Availability    string             `json:"availability"`
	Reason          string             `json:"reason"`
	MetricCatalog   []foundationMetric `json:"metric_catalog"`
}

type foundationSpec struct {
	id, family, unit, kind, source, route, scope, status, gap string
	target                                                    float64
	operator                                                  string
}

// Only actual retained producers are named. Process-local counters, sampled
// traces and business status snapshots cannot establish complete window rates.
var foundationSpecs = []foundationSpec{
	{"website_users", "website", "count", "observed", "consented_web_traffic_events", "analytics/web", "consented_visitors_not_accounts", "unknown", "read_source_route_with_trusted_history_coverage", 0, ""},
	{"website_sessions", "website", "count", "observed", "consented_web_traffic_events", "analytics/web", "consented_session_ids", "unknown", "read_source_route_with_trusted_history_coverage", 0, ""},
	{"website_session_frequency", "website", "sessions/user", "derived", "consented_web_traffic_events", "analytics/web", "sessions_per_consented_visitor_in_window", "unknown", "read_source_route_with_nonempty_user_denominator", 0, ""},
	{"website_returning_visitors", "website", "count", "unsupported", "consented_web_traffic_events", "analytics/web", "returning_consented_visitors_not_accounts", "unsupported", "no_reviewed_admin_returning_visitor_history_aggregate", 0, ""},
	{"website_engagement", "website", "seconds/session", "derived", "consented_visible_heartbeats", "analytics/web", "visible_event_intervals_capped_at_45_seconds_not_continuous_attention", "unknown", "read_source_route_with_heartbeat_and_history_coverage", 0, ""},
	{"website_realtime", "website", "count", "observed", "consented_website_heartbeat", "analytics/realtime", "active_visitors_in_5m_not_livestreams", "unknown", "read_source_route_with_heartbeat_coverage", 0, ""},
	{"website_acquisition", "website", "count", "unsupported", "consented_web_traffic_events", "analytics/web", "acquisition_channels", "unsupported", "referrer_host_exists_but_no_reviewed_admin_acquisition_channel_aggregate", 0, ""},
	{"website_to_signup_conversion", "website", "percent", "unsupported", "none", "overview", "visitor_to_customer_identity_join", "unsupported", "no_reviewed_consented_website_visitor_to_customer_identity_attribution", 0, ""},
	{"studio_users", "studio", "count", "observed", "consented_authenticated_product_usage_events", "analytics/studio", "consented_workspace_user_pairs_not_accounts", "unknown", "read_source_route_with_trusted_history_coverage", 0, ""},
	{"studio_sessions", "studio", "count", "observed", "consented_authenticated_product_usage_events", "analytics/studio", "authenticated_session_ids", "unknown", "read_source_route_with_trusted_history_coverage", 0, ""},
	{"studio_engagement", "studio", "seconds/session", "derived", "consented_studio_visible_heartbeats", "analytics/studio", "visible_event_intervals_capped_at_45_seconds_not_continuous_attention", "unknown", "read_source_route_with_heartbeat_and_history_coverage", 0, ""},
	{"studio_session_frequency", "studio", "sessions/user", "derived", "consented_authenticated_product_usage_events", "analytics/studio", "sessions_per_authenticated_user_in_window", "unknown", "read_source_route_with_nonempty_user_denominator", 0, ""},
	{"studio_retention_d7", "studio", "ratio", "derived", "consented_authenticated_product_usage_events", "analytics/studio", "repeat_activity_not_signup_or_live_retention", "unknown", "read_source_route_with_complete_eight_day_followup", 0, ""},
	{"studio_realtime", "studio", "count", "observed", "consented_studio_heartbeat", "analytics/realtime", "online_authenticated_users_in_2m_not_livestreams", "unknown", "read_source_route_with_heartbeat_coverage", 0, ""},
	{"studio_active_shops", "studio", "count", "unsupported", "consented_authenticated_product_usage_events", "analytics/studio", "distinct_active_tenants", "unsupported", "tenant_scope_exists_but_no_reviewed_admin_distinct_active_shop_aggregate", 0, ""},
	{"website_geo_coverage", "geography", "percent", "derived", "consented_coarse_regions", "data-quality", "observed_website_events_unknown_regions_retained", "unknown", "analytics_quality_unavailable", 0, ""},
	{"studio_geo_coverage", "geography", "percent", "derived", "consented_coarse_regions", "data-quality", "observed_studio_events_unknown_regions_retained", "unknown", "analytics_quality_unavailable", 0, ""},
	{"livestream_concurrency", "livestream", "count", "unsupported", "stream_sessions_business_status", "dashboard", "current_provider_confirmed_on_air_sessions", "partial", "business_live_status_has_no_freshness_or_current_provider_confirmation", 0, ""},
	{"successful_sessions_count", "presentation", "count", "observed", "platform_admin_business_executions_v1", "dashboard", "distinct_final_business_sessions_last_execution_ended_after_evidenced_broadcast", "unknown", "window_measurement_served_by_dashboard_route", 8, "gte"},
	{"failed_sessions_count", "presentation", "count", "observed", "platform_admin_business_executions_v1", "dashboard", "distinct_final_business_sessions_last_execution_failed", "unknown", "window_measurement_served_by_dashboard_route", 0, ""},
	{"ai_live_hours_per_shop_week", "presentation", "hours/shop/week", "derived", "platform_admin_business_executions_v1", "dashboard", "exact_generation_first_evidenced_broadcast_to_terminal_per_live_shop_week", "unknown", "window_measurement_served_by_dashboard_route", 2, "gte"},
	{"time_to_first_live_ms", "presentation", "ms", "derived", "platform_admin_business_cohorts_v1", "dashboard", "median_workspace_creation_to_first_evidenced_broadcast_not_yet_live_excluded", "unknown", "window_measurement_served_by_dashboard_route", 1800000, "lte"},
	{"comment_answer_correctness_rate", "presentation", "percent", "unsupported", "none", "dashboard", "reviewed_delivered_answers", "unsupported", "no_correlated_delivered_answer_review_rubric_or_complete_denominator", 70, "gte"},
	{"shops_live_week4", "presentation", "count", "derived", "platform_admin_business_cohorts_v1+platform_admin_business_executions_v1", "dashboard", "mature_first_live_cohort_shops_with_evidenced_broadcast_21d_to_28d", "unknown", "window_measurement_served_by_dashboard_route", 2, "gte"},
	{"live_retention_week4", "presentation", "percent", "derived", "platform_admin_business_cohorts_v1+platform_admin_business_executions_v1", "dashboard", "mature_first_live_cohort_share_with_evidenced_broadcast_21d_to_28d", "unknown", "window_measurement_served_by_dashboard_route", 0, ""},
	{"trial_paid_status", "presentation", "count", "observed", "canonical_current_subscriptions_and_valid_payment_orders", "users", "current_subscription_status_separate_from_historical_payment", "partial", "current_subscription_facts_available_on_users_trial_enrollment_and_aggregate_not_produced", 1, "gte"},
	{"trial_to_paid_conversion", "presentation", "percent", "unsupported", "none", "dashboard", "historical_trial_enrollment_to_paid_transition", "unsupported", "no_canonical_trial_enrollment_or_trial_to_payment_attribution", 0, ""},
	{"provider_cost_per_live_minute", "presentation", "USD/minute", "unsupported", "none", "dashboard", "actual_vendor_billable_cost_over_actual_on_air_minutes", "unsupported", "actual_vendor_bill_coverage_and_complete_on_air_minute_denominator_missing", 0, ""},
	{"configured_provider_rate_per_minute", "presentation", "USD/minute", "configured_estimate", "operator_configured_provider_rates", "data-quality", "sum_of_configured_rates_assumes_all_four_providers_per_minute_not_actual_live_cost", "unknown", "all_four_finite_nonnegative_cost_inputs_required", 0, ""},
	{"sean_ellis_score", "manual", "percent", "manual", "none", "feedback/summary", "dedicated_manual_survey_rubric", "unsupported", "no_dedicated_sean_ellis_question_response_and_eligible_denominator", 0, ""},
	{"voice_score", "manual", "score/10", "manual", "none", "feedback/summary", "dedicated_manual_voice_review_rubric", "unsupported", "no_dedicated_voice_review_form_and_rubric_not_generic_feedback_rating", 0, ""},
	{"request_volume", "operability", "count", "unsupported", "request_logs_and_sampled_traces", "data-quality", "complete_bounded_service_requests", "unsupported", "no_privacy_safe_complete_request_aggregate_admin_read_model", 0, ""},
	{"request_error_rate", "operability", "percent", "unsupported", "request_logs_and_sampled_traces", "data-quality", "service_errors_over_all_requests", "unsupported", "no_complete_service_request_denominator_and_error_classification", 0, ""},
	{"request_latency_p95_ms", "operability", "ms", "unsupported", "request_logs_and_sampled_traces", "data-quality", "complete_bounded_service_request_duration_distribution", "unsupported", "no_complete_request_duration_histogram_admin_read_model", 0, ""},
	{"dependency_health", "operability", "state", "unsupported", "process_local_realtime_consumer_state", "data-quality", "whole_service_dependency_or_provider_health", "partial", "local_consumer_state_not_complete_dependency_health_no_admin_bridge", 0, ""},
	{"queue_delivery_drop_rate", "operability", "percent", "unsupported", "process_local_realtime_prometheus", "data-quality", "subscriber_delivery_attempts_not_published_events", "unsupported", "no_durable_windowed_delivered_plus_dropped_denominator_admin_read_model", 0, ""},
	{"service_saturation", "operability", "percent", "unsupported", "process_local_realtime_subscriber_gauges", "data-quality", "resource_utilization_over_configured_capacity", "unsupported", "no_capacity_denominator_or_bounded_admin_saturation_read_model", 0, ""},
	{"service_freshness", "operability", "seconds", "unsupported", "analytics_ingestion_freshness_only", "data-quality", "whole_service_heartbeat_coverage", "partial", "analytics_event_freshness_not_whole_service_heartbeat_coverage", 0, ""},
	{"website_source_freshness", "operability", "seconds", "derived", "consented_web_traffic_events", "data-quality", "latest_ingestion_in_selected_window_not_service_health", "unknown", "analytics_quality_unavailable", 0, ""},
	{"studio_source_freshness", "operability", "seconds", "derived", "consented_authenticated_product_usage_events", "data-quality", "latest_ingestion_in_selected_window_not_service_health", "unknown", "analytics_quality_unavailable", 0, ""},
	{"llm_error_rate", "operability", "percent", "unsupported", "none", "dashboard", "all_provider_attempts", "unsupported", "no_complete_provider_attempt_denominator", 0, ""},
	{"tts_error_rate", "operability", "percent", "unsupported", "none", "dashboard", "all_provider_attempts", "unsupported", "no_complete_provider_attempt_denominator", 0, ""},
	{"lemonslice_error_rate", "operability", "percent", "unsupported", "none", "dashboard", "all_provider_attempts", "unsupported", "no_complete_provider_attempt_denominator", 0, ""},
	{"slo_error_budget", "operability", "percent", "unsupported", "none", "data-quality", "configured_slo_over_complete_measurement", "unsupported", "no_configured_slo_target_and_complete_measurement", 0, ""},
}

func (h *handler) foundationQuality(quality AnalyticsDataQualityReport, q analyticsBrowserQuery, now time.Time, ready bool) foundationQualityReport {
	out := foundationQualityReport{AnalyticsDataQualityReport: quality, ContractVersion: "1.0", ObservedAt: now.UTC(), Window: window{q.From, q.To}, TimeZone: "UTC", Availability: "partial", Reason: "catalog_contains_missing_or_partial_producers", MetricCatalog: make([]foundationMetric, 0, len(foundationSpecs))}
	if !ready {
		out.Reason = "analytics_unavailable_catalog_preserved"
		missing := AnalyticsMetric{Availability: "unavailable", Reason: "analytics_unavailable"}
		surface := func(name string) AnalyticsQualitySurface {
			return AnalyticsQualitySurface{Surface: name, From: q.From, To: q.To, CoverageScope: "observed_events", LatestIngested: AnalyticsTimestamp{Availability: "unavailable"}, LatestOccurred: AnalyticsTimestamp{Availability: "unavailable"}, Freshness: missing, IngestionLag: missing, HeartbeatProducer: missing, GeoCoverage: missing, ConsentedCoverage: AnalyticsMetric{Availability: "unsupported", Reason: "no_complete_consent_denominator"}, DuplicateEvents: AnalyticsMetric{Availability: "unsupported", Reason: "no_durable_duplicate_counter"}, RejectedEvents: AnalyticsMetric{Availability: "unsupported", Reason: "no_durable_rejection_counter"}}
		}
		out.Website, out.Studio = surface("website"), surface("studio")
	}
	actual := map[string]AnalyticsMetric{"website_geo_coverage": out.Website.GeoCoverage, "studio_geo_coverage": out.Studio.GeoCoverage, "website_source_freshness": out.Website.Freshness, "studio_source_freshness": out.Studio.Freshness}
	for _, s := range foundationSpecs {
		m := foundationMetric{metric: missingMetric(s.id, s.family, s.unit, s.status, s.gap), MeasurementKind: s.kind, Source: s.source, SourceRoute: adminPrefix + s.route, CoverageScope: s.scope, ProducerGap: s.gap, BlockedCards: []string{s.id}}
		m.LatestSourceEventAt = AnalyticsTimestamp{Availability: "unknown"}
		m.SourceFreshness = AnalyticsMetric{Availability: "unsupported", Reason: "no_complete_source_freshness_producer"}
		var surface *AnalyticsQualitySurface
		switch s.family {
		case "website":
			surface = &out.Website
		case "studio":
			surface = &out.Studio
		}
		if s.id == "website_geo_coverage" || s.id == "website_source_freshness" {
			surface = &out.Website
		}
		if s.id == "studio_geo_coverage" || s.id == "studio_source_freshness" {
			surface = &out.Studio
		}
		if surface != nil {
			m.LatestSourceEventAt, m.SourceFreshness = surface.LatestIngested, surface.Freshness
			if validateMetric(m.SourceFreshness) != nil {
				m.SourceFreshness = AnalyticsMetric{Availability: "unknown", Reason: "invalid_numeric_source_evidence"}
			}
			if validateTimestamp(m.LatestSourceEventAt) != nil {
				m.LatestSourceEventAt = AnalyticsTimestamp{Availability: "unknown"}
			}
		}
		if s.operator != "" {
			v := s.target
			m.Target = &v
			m.TargetOperator = s.operator
		}
		if a, ok := actual[s.id]; ok && ready {
			if validateMetric(a) == nil && (s.unit != "percent" || a.Value == nil || *a.Value <= 100) {
				m.Availability, m.Value = a.Availability, a.Value
				if a.Reason != "" {
					m.Reason = strptr(a.Reason)
				}
				if a.Availability == "available" {
					m.Reason = strptr("recorded_consented_event_aggregate_in_selected_window")
					m.ProducerGap = ""
					m.BlockedCards = []string{}
				}
			} else {
				m.Availability, m.Value, m.Reason = "unknown", nil, strptr("invalid_numeric_source_evidence")
				m.ProducerGap = "valid_numeric_source_evidence_required"
			}
		}
		if s.id == "configured_provider_rate_per_minute" {
			m.Inputs = h.cfg.costInputs()
			rate := 0.0
			complete := true
			for _, in := range m.Inputs {
				if in.Value == nil {
					complete = false
					break
				}
				rate += *in.Value
			}
			if complete && !math.IsNaN(rate) && !math.IsInf(rate, 0) {
				m.Availability = "available"
				m.Value = &rate
				m.Reason = strptr("configured_estimate_assumes_all_four_provider_rates_per_minute_not_actual_spend")
				m.ProducerGap = ""
				m.BlockedCards = []string{}
			}
		}
		out.MetricCatalog = append(out.MetricCatalog, m)
	}
	return out
}
