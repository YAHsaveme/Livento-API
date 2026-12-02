package main

import (
	"math"
	"time"
)

const businessTimeZone = "Asia/Ho_Chi_Minh"

// businessLocation is the zone every report bucket is expressed in. time/tzdata is embedded (analytics_evidence.go), so
// the lookup does not depend on the host; Vietnam has no daylight saving time, so the fixed +07:00 fallback names the
// same instants if the lookup ever failed.
var businessLocation = func() *time.Location {
	if loc, err := time.LoadLocation(businessTimeZone); err == nil {
		return loc
	}
	return time.FixedZone(businessTimeZone, 7*60*60)
}()

// inBusinessZone expresses a bucket start read from PostgreSQL in the business time zone. pgx decodes timestamptz into
// the process-local zone, so without this the same day bucket was rendered as "…T00:00:00+07:00" on a UTC+7 host and as
// the previous calendar day's "…T17:00:00Z" on a UTC host (CI runners, containers): the same instant, but a reader of the
// date part saw the wrong day. The analytics buckets (analyticsBucketStart) already use this zone.
func inBusinessZone(t time.Time) time.Time {
	return t.In(businessLocation)
}

func businessObservedAt(q businessQuery) time.Time {
	if !q.ObservedAt.IsZero() {
		return q.ObservedAt.UTC()
	}
	return time.Now().UTC()
}

func observedValue(value float64, reason string) adminMeasuredValue {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return unknownValue("non_finite_source_or_calculation")
	}
	out := measured(value)
	out.Reason = reason
	return out
}

func observedRate(numerator, denominator int64, reason string) adminRateValue {
	out := adminRateValue{adminMeasuredValue: unknownValue("no_eligible_denominator"), Numerator: &numerator, Denominator: &denominator}
	if denominator < 0 || numerator < 0 || numerator > denominator {
		out.adminMeasuredValue = unknownValue("invalid_rate_evidence")
		out.Numerator, out.Denominator = nil, nil
		return out
	}
	if denominator > 0 && numerator >= 0 && numerator <= denominator {
		out.adminMeasuredValue = observedValue(100*float64(numerator)/float64(denominator), reason)
	}
	return out
}

// paidCount is paid-time revenue evidence; cohortPaid is a DIFFERENT numerator:
// orders created in the selected window with valid payment before its end.
// All statuses (including pending) belong to the order-cohort denominator.
func finalizeRevenue(out *AdminRevenueResult, amount float64, cohortPaid, firstPayers int64, previous float64) {
	out.PaidRevenue = observedValue(amount, "recorded_valid_paid_orders_by_paid_at_not_gmv_or_credit_grants")
	out.AOV = unknownValue("no_valid_paid_order_denominator")
	if out.PaidCount > 0 && out.PaidRevenue.Value != nil {
		out.AOV = observedValue(amount/float64(out.PaidCount), "valid_paid_revenue_over_valid_paid_orders")
	}
	out.PaymentSuccessRate = observedRate(cohortPaid, out.Transactions, "valid_payments_before_window_end_over_all_orders_created_in_window_including_pending_not_provider_attempts")
	out.FirstTimePayers = observedValue(float64(firstPayers), "first_ever_recorded_valid_payment_all_retained_history_plan_filter_applied_after_first_order")
	out.PreviousPeriod.PaidRevenue = observedValue(previous, "equal_duration_preceding_window_valid_paid_orders")
	out.PreviousPeriod.DeltaVND = unknownValue("finite_current_and_previous_revenue_required")
	out.PreviousPeriod.DeltaPercent = unknownValue("nonzero_previous_revenue_required")
	if out.PaidRevenue.Value != nil && out.PreviousPeriod.PaidRevenue.Value != nil {
		out.PreviousPeriod.DeltaVND = observedValue(amount-previous, "current_minus_previous_valid_paid_revenue")
		if previous > 0 {
			out.PreviousPeriod.DeltaPercent = observedValue(100*(amount-previous)/previous, "current_minus_previous_over_previous_valid_paid_revenue")
		}
	}
}
