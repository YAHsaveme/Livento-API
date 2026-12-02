package main

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

type AdminFunnelStep struct {
	ID             string         `json:"id"`
	Count          int64          `json:"count"`
	ConversionRate adminRateValue `json:"conversion_rate"`
	Source         string         `json:"source"`
	Population     string         `json:"population"`
	Availability   string         `json:"availability"`
	DropOff        adminRateValue `json:"drop_off"`
}

type AdminFunnelDropOff struct {
	FromStep string         `json:"from_step"`
	ToStep   string         `json:"to_step"`
	Count    int64          `json:"count"`
	Rate     adminRateValue `json:"rate"`
}

type AdminFunnelBucket struct {
	At              time.Time      `json:"at"`
	EligibleSignups int64          `json:"eligible_signups"`
	Converted       int64          `json:"converted"`
	MaturingSignups int64          `json:"maturing_signups"`
	ConversionRate  adminRateValue `json:"conversion_rate"`
}

type AdminSignupPaymentFunnel struct {
	ID                      string              `json:"id"`
	Availability            string              `json:"availability"`
	Reason                  string              `json:"reason"`
	Window                  window              `json:"window"`
	ObservedAt              time.Time           `json:"observed_at"`
	Bucket                  string              `json:"bucket"`
	TimeZone                string              `json:"time_zone"`
	Identity                string              `json:"identity"`
	ConversionWindowSeconds int64               `json:"conversion_window_seconds"`
	FollowupPolicy          string              `json:"followup_policy"`
	Steps                   []AdminFunnelStep   `json:"steps"`
	OverallConversion       adminRateValue      `json:"overall_conversion"`
	DropOffCount            adminMeasuredValue  `json:"drop_off_count"`
	DropOffRate             adminRateValue      `json:"drop_off_rate"`
	LargestDropOff          *AdminFunnelDropOff `json:"largest_drop_off"`
	MaturingSignups         adminMeasuredValue  `json:"maturing_signups"`
	P50Seconds              adminMeasuredValue  `json:"p50_time_to_convert_seconds"`
	Series                  []AdminFunnelBucket `json:"series"`
}

func unavailableSignupPayment(availability, reason string) AdminSignupPaymentFunnel {
	missing := adminMeasuredValue{Availability: availability, Reason: reason}
	return AdminSignupPaymentFunnel{
		ID: "signup_to_first_paid_30d", Availability: availability, Reason: reason,
		Identity:                "canonical_user_id_not_website_session_or_workspace",
		ConversionWindowSeconds: 30 * 24 * 60 * 60,
		FollowupPolicy:          "only_signups_with_complete_30_day_followup_before_window_end_in_denominator",
		Steps:                   []AdminFunnelStep{}, Series: []AdminFunnelBucket{},
		OverallConversion: adminRateValue{adminMeasuredValue: missing}, DropOffCount: missing,
		DropOffRate: adminRateValue{adminMeasuredValue: missing}, MaturingSignups: missing, P50Seconds: missing,
	}
}

func signupPaymentMeasurements(eligible, converted, maturing int64, p50 *float64) AdminSignupPaymentFunnel {
	out := unavailableSignupPayment("unknown", "invalid_ordered_cohort_evidence")
	if eligible < 0 || converted < 0 || converted > eligible || maturing < 0 ||
		(p50 != nil && (converted == 0 || *p50 < 0 || *p50 >= float64(out.ConversionWindowSeconds) || math.IsNaN(*p50) || math.IsInf(*p50, 0))) {
		return out
	}
	out.Availability, out.Reason = "available", "recorded_signup_to_first_valid_payment_mature_user_cohort_not_marketing_or_trial_conversion"
	out.OverallConversion = observedRate(converted, eligible, "converted_users_over_mature_signup_users")
	out.Steps = []AdminFunnelStep{
		{ID: "signup", Count: eligible, ConversionRate: observedRate(eligible, eligible, "eligible_mature_cohort_entry"),
			Source: "platform_admin_customers_v1.signup_at", Population: "canonical_user_id", Availability: "available",
			DropOff: adminRateValue{adminMeasuredValue: unknownValue("cohort_entry_has_no_previous_stage")}},
		{ID: "first_paid", Count: converted, ConversionRate: out.OverallConversion,
			Source: "platform_admin_revenue_v1+paidEvidence", Population: "canonical_user_id", Availability: "available",
			DropOff: observedRate(eligible-converted, eligible, "nonconverting_mature_users_over_mature_signup_users")},
	}
	out.DropOffCount = observedValue(float64(eligible-converted), "mature_signups_without_valid_first_payment_within_30_days")
	out.DropOffRate = observedRate(eligible-converted, eligible, "nonconverting_mature_users_over_mature_signup_users")
	out.MaturingSignups = observedValue(float64(maturing), "excluded_signups_with_less_than_30_days_followup")
	out.P50Seconds = unknownValue("no_ordered_converted_user_timestamps")
	if p50 != nil {
		out.P50Seconds = observedValue(*p50, "median_seconds_signup_to_first_valid_payment_for_mature_converters")
	}
	if eligible > converted {
		out.LargestDropOff = &AdminFunnelDropOff{FromStep: "signup", ToStep: "first_paid", Count: eligible - converted, Rate: out.DropOffRate}
	}
	return out
}

// One snapshot query: canonical user IDs dedupe signups/payments. Each user's
// first valid paid order is selected across ALL retained history, with order_id
// breaking timestamp ties. Conversion is ordered and in [signup, signup+30d).
// Immature signup cohorts are shown separately, never labeled as drop-offs.
const signupPaymentSQL = `WITH cohort AS (
 SELECT c.user_id,c.signup_at FROM public.platform_admin_customers_v1 c
 WHERE c.signup_at >= $1 AND c.signup_at < $2
), first_paid AS (
 SELECT DISTINCT ON (r.user_id) r.user_id,r.paid_at
 FROM public.platform_admin_revenue_v1 r JOIN cohort c ON c.user_id=r.user_id
 WHERE ` + paidEvidence + ` AND r.paid_at < $2
 ORDER BY r.user_id,r.paid_at,r.order_id
), attributed AS (
 SELECT date_trunc($3,c.signup_at AT TIME ZONE 'Asia/Ho_Chi_Minh') AT TIME ZONE 'Asia/Ho_Chi_Minh' AS bucket_at,
 c.signup_at+interval '720 hours' <= $2 AS mature,
 f.paid_at >= c.signup_at AND f.paid_at < c.signup_at+interval '720 hours' AS converted,
 extract(epoch FROM f.paid_at-c.signup_at)::double precision AS seconds
 FROM cohort c LEFT JOIN first_paid f ON f.user_id=c.user_id
) SELECT NULL::timestamptz AS bucket_at,count(*) FILTER(WHERE mature),count(*) FILTER(WHERE mature AND converted),
 count(*) FILTER(WHERE NOT mature),percentile_cont(0.5) WITHIN GROUP(ORDER BY seconds) FILTER(WHERE mature AND converted)
 FROM attributed
 UNION ALL
 SELECT bucket_at,count(*) FILTER(WHERE mature),count(*) FILTER(WHERE mature AND converted),
 count(*) FILTER(WHERE NOT mature),NULL::double precision
 FROM attributed GROUP BY bucket_at ORDER BY bucket_at NULLS FIRST LIMIT 368`

func readSignupPayment(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminSignupPaymentFunnel, error) {
	q.ObservedAt = businessObservedAt(q)
	out := unavailableSignupPayment("unsupported", "signup_payment_funnel_filters_not_supported")
	out.Window, out.Bucket, out.TimeZone, out.ObservedAt = window{q.From, q.To}, q.Bucket, businessTimeZone, q.ObservedAt
	if q.Search != "" || q.Plan != "" || q.State != "" {
		return out, nil
	}
	rows, err := tx.Query(ctx, signupPaymentSQL, q.From, q.To, q.Bucket)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	series := []AdminFunnelBucket{}
	for rows.Next() {
		var at *time.Time
		var eligible, converted, maturing int64
		var p50 *float64
		if err := rows.Scan(&at, &eligible, &converted, &maturing, &p50); err != nil {
			return out, err
		}
		if at == nil {
			out = signupPaymentMeasurements(eligible, converted, maturing, p50)
			out.Window, out.Bucket, out.TimeZone, out.ObservedAt = window{q.From, q.To}, q.Bucket, businessTimeZone, q.ObservedAt
		} else {
			series = append(series, AdminFunnelBucket{At: inBusinessZone(*at), EligibleSignups: eligible, Converted: converted, MaturingSignups: maturing, ConversionRate: observedRate(converted, eligible, "converted_users_over_mature_signup_users")})
		}
	}
	if out.Availability == "available" {
		out.Series = series
	}
	return out, rows.Err()
}
